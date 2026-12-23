package engine

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
)

func doc(t *testing.T, s string) Doc {
	t.Helper()
	var d Doc
	dec := json.NewDecoder(strings.NewReader(s))
	dec.UseNumber()
	if err := dec.Decode(&d); err != nil {
		t.Fatal(err)
	}
	return d
}

func testSnap(t *testing.T) *Snapshot {
	return &Snapshot{Objects: map[string][]*LiveObj{
		Groups: {
			liveGroup(doc(t, `{"id":"g1","name":"admins","friendlyName":"Admins","customClaims":[{"key":"role","value":"admin"}],"ldapId":null}`), true),
			liveGroup(doc(t, `{"id":"g2","name":"ldap-staff","friendlyName":"Staff","customClaims":[],"ldapId":"cn=staff"}`), true),
		},
		Clients: {
			liveClient(doc(t, `{"id":"grafana","name":"Grafana","notes":"","disabled":true,"callbackURLs":["https://b","https://a"],"logoutCallbackURLs":null,
				"backchannelLogoutURL":"","isPublic":false,"pkceEnabled":false,"requiresReauthentication":false,
				"requiresPushedAuthorizationRequests":false,"skipConsent":false,"deviceCodeEnabled":true,"tokenSigningAlg":"",
				"claimMappingPolicyId":"","launchURL":null,"isGroupRestricted":true,
				"accessTokenDurationMinutes":60,"refreshTokenDurationMinutes":43200,"hasLogo":true,"clientType":"standard",
				"credentials":{"secrets":[{"id":"s1"}]},"allowedUserGroups":[{"id":"g1","name":"admins"}]}`)),
			liveClient(doc(t, `{"id":"https://app.example/cimd.json","name":"CIMD","clientType":"cimd","credentials":{}}`)),
		},
	}}
}

func plan(t *testing.T, snap *Snapshot, desired string, rotate map[string]bool) (*Plan, error) {
	t.Helper()
	want, err := ParseDesired([]byte(desired))
	if err != nil {
		t.Fatal(err)
	}
	return MakePlan(snap, want, rotate)
}

func TestImportRoundTripHasNoChanges(t *testing.T) {
	snap := testSnap(t)
	var buf bytes.Buffer
	if err := Import(&buf, snap, "https://auth.example", "2.19.1"); err != nil {
		t.Fatal(err)
	}
	// The imported module, as the Nix module would serialize it.
	desired := `{"groups":[{"name":"admins","friendlyName":"Admins","customClaims":{"role":"admin"}}],
		"clients":[{"id":"grafana","name":"Grafana","callbackURLs":["https://a","https://b"],"isPublic":false,"pkceEnabled":false,
		"requiresReauthentication":false,"requiresPushedAuthorizationRequests":false,"skipConsent":false,"isGroupRestricted":true,
		"accessTokenDurationMinutes":60,"refreshTokenDurationMinutes":43200,"allowedUserGroups":["admins"]}]}`
	for _, want := range []string{`"ldap-staff"`, `CIMD`} {
		if strings.Contains(buf.String(), want) {
			t.Errorf("import includes protected object %s:\n%s", want, buf.String())
		}
	}
	p, err := plan(t, snap, desired, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Ops) != 0 {
		t.Fatalf("want no changes, got %+v", p.Ops)
	}
}

func TestUndeclaredFieldsKeepLiveValues(t *testing.T) {
	p, err := plan(t, testSnap(t), `{"clients":[{"id":"grafana","notes":"dashboards"}]}`, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Ops) != 1 || len(p.Ops[0].Changes) != 1 || p.Ops[0].Changes[0].Path != "notes" {
		t.Fatalf("want one notes change, got %+v", p.Ops)
	}
	body := p.Ops[0].Body
	if !boolOf(body["isGroupRestricted"]) || len(stringsOf(body["allowedUserGroups"])) != 1 {
		t.Fatalf("update body lost live fields: %v", body)
	}
}

func TestCustomClaimsReplaceLiveSet(t *testing.T) {
	p, err := plan(t, testSnap(t), `{"groups":[{"name":"admins","customClaims":{"team":"ops"}}]}`, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Ops) != 1 {
		t.Fatalf("want one update, got %+v", p.Ops)
	}
	claims := p.Ops[0].Body["customClaims"].(map[string]any)
	if len(claims) != 1 || claims["team"] != "ops" {
		t.Fatalf("claims = %v, want exactly team=ops", claims)
	}
}

func TestAccessWideningIsRisky(t *testing.T) {
	cases := map[string]string{
		"group restriction off": `{"id":"grafana","isGroupRestricted":false,"allowedUserGroups":[]}`,
		"public":                `{"id":"grafana","isPublic":true}`,
		"back on":               `{"id":"grafana","disabled":false}`,
		"new callback URL":      `{"id":"grafana","callbackURLs":["https://a","https://b","https://evil"]}`,
	}
	for name, c := range cases {
		p, err := plan(t, testSnap(t), `{"clients":[`+c+`]}`, nil)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if len(p.Risky()) != 1 {
			t.Errorf("%s: want one risky change, got %v", name, p.Risky())
		}
	}
	p, err := plan(t, testSnap(t), `{"clients":[{"id":"grafana","callbackURLs":["https://a"]}]}`, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Ops) != 1 || len(p.Risky()) != 0 {
		t.Errorf("removing a callback URL: want one safe update, got %+v", p.Ops)
	}
}

func TestPruneKeepsProtectedObjects(t *testing.T) {
	p, err := plan(t, testSnap(t), `{"prune":{"groups":true,"clients":true}}`, nil)
	if err != nil {
		t.Fatal(err)
	}
	var deleted []string
	for _, op := range p.Ops {
		if op.Action == "delete" {
			deleted = append(deleted, op.Kind+"/"+op.Key)
		}
		if len(op.Risky) == 0 {
			t.Errorf("delete of %s is not risky", op.Key)
		}
	}
	if strings.Join(deleted, " ") != "clients/grafana groups/admins" {
		t.Fatalf("deleted %v, want the client before its group and no protected objects", deleted)
	}
}

func TestReferenceToPrunedGroupFails(t *testing.T) {
	_, err := plan(t, testSnap(t), `{"prune":{"groups":true},"clients":[{"id":"grafana"}]}`, nil)
	if err == nil || !strings.Contains(err.Error(), "prune.groups deletes") {
		t.Fatalf("want a pruned-reference error, got %v", err)
	}
}

func TestConfidentialClientNeedsASecret(t *testing.T) {
	snap := testSnap(t)
	snap.Objects[Clients] = append(snap.Objects[Clients], liveClient(doc(t, `{"id":"cli","name":"CLI","isPublic":true,"pkceEnabled":true,"clientType":"standard","credentials":{}}`)))
	desired := `{"clients":[{"id":"cli","isPublic":false,"sink":{"command":["true"]}}]}`
	if _, err := plan(t, snap, desired, nil); err == nil || !strings.Contains(err.Error(), "--rotate clients/cli") {
		t.Fatalf("want a missing-secret error, got %v", err)
	}
	p, err := plan(t, snap, desired, map[string]bool{"clients/cli": true})
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Ops) != 2 || p.Ops[0].Action != "update" || p.Ops[1].Action != "rotate" {
		t.Fatalf("want an update then a rotation, got %+v", p.Ops)
	}
}

func TestSecretsNeedASink(t *testing.T) {
	_, err := plan(t, testSnap(t), `{"clients":[{"id":"new","name":"New"}]}`, nil)
	if err == nil || !strings.Contains(err.Error(), "needs a sink") {
		t.Fatalf("create without sink: got %v", err)
	}
	if _, err := plan(t, testSnap(t), `{"clients":[{"id":"new","name":"New","isPublic":true}]}`, nil); err != nil {
		t.Fatalf("public client needs no sink: %v", err)
	}
	_, err = plan(t, testSnap(t), `{"clients":[{"id":"grafana"}]}`, map[string]bool{"clients/grafana": true})
	if err == nil || !strings.Contains(err.Error(), "needs a sink") {
		t.Fatalf("rotate without sink: got %v", err)
	}
	p, err := plan(t, testSnap(t), `{"clients":[{"id":"grafana","sink":{"command":["true"]}}]}`, map[string]bool{"clients/grafana": true})
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Ops) != 1 || p.Ops[0].Action != "rotate" || len(p.Ops[0].OldSecrets) != 1 || len(p.Risky()) != 1 {
		t.Fatalf("want one risky rotation deleting s1, got %+v", p.Ops)
	}
}
