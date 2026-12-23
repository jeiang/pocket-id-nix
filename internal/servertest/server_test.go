//go:build server

// Package servertest runs plan/apply against a throwaway Pocket ID server
// started by scripts/server-test.sh.
package servertest

import (
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jeiang/pocket-id-nix/internal/engine"
	"github.com/jeiang/pocket-id-nix/internal/pidapi"
)

func client(t *testing.T) *pidapi.Client {
	t.Helper()
	url, key := os.Getenv("PID_TEST_URL"), os.Getenv("PID_TEST_API_KEY")
	if url == "" || key == "" {
		t.Skip("PID_TEST_URL and PID_TEST_API_KEY not set; run scripts/server-test.sh")
	}
	c := pidapi.New(url, key)
	if err := c.CheckVersion(context.Background()); err != nil {
		t.Fatal(err)
	}
	return c
}

func mustPlan(t *testing.T, c *pidapi.Client, desired any, rotate ...string) *engine.Plan {
	t.Helper()
	p, err := tryPlan(c, desired, rotate...)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func tryPlan(c *pidapi.Client, desired any, rotate ...string) (*engine.Plan, error) {
	b, _ := json.Marshal(desired)
	want, err := engine.ParseDesired(b)
	if err != nil {
		return nil, err
	}
	snap, err := engine.Fetch(context.Background(), c)
	if err != nil {
		return nil, err
	}
	r := map[string]bool{}
	for _, x := range rotate {
		r[x] = true
	}
	return engine.MakePlan(snap, want, r)
}

func apply(t *testing.T, c *pidapi.Client, p *engine.Plan, risky bool) {
	t.Helper()
	if err := engine.Apply(context.Background(), c, p, engine.ApplyOptions{AllowRisky: risky, Log: io.Discard}); err != nil {
		t.Fatal(err)
	}
}

// converge applies desired and checks that the next plan is empty, which
// fails if a field the tool sends does not come back from the server.
func converge(t *testing.T, c *pidapi.Client, desired any, risky bool) {
	t.Helper()
	apply(t, c, mustPlan(t, c, desired), risky)
	if p := mustPlan(t, c, desired); len(p.Ops) > 0 {
		var sb strings.Builder
		p.Render(&sb)
		t.Fatalf("plan after apply is not empty:\n%s", sb.String())
	}
}

func live(t *testing.T, c *pidapi.Client, id string) map[string]any {
	t.Helper()
	var d map[string]any
	if err := c.Do(context.Background(), "GET", "/admin/clients/"+id, nil, &d); err != nil {
		t.Fatal(err)
	}
	return d
}

func secretsOf(d map[string]any) []map[string]any {
	creds, _ := d["credentials"].(map[string]any)
	l, _ := creds["secrets"].([]any)
	out := []map[string]any{}
	for _, e := range l {
		out = append(out, e.(map[string]any))
	}
	return out
}

// sunk reads the secret the sink wrote and checks it is the client's only
// live secret.
func sunk(t *testing.T, c *pidapi.Client, file, clientID string) string {
	t.Helper()
	b, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	var secret string
	if err := json.Unmarshal(b, &secret); err != nil || secret == "" {
		t.Fatalf("sink got %q, want a JSON string", b)
	}
	s := secretsOf(live(t, c, clientID))
	if len(s) != 1 || !strings.HasPrefix(secret, s[0]["prefix"].(string)) {
		t.Fatalf("live secrets %v do not match the sunk secret", s)
	}
	return secret
}

type obj = map[string]any

func TestLifecycle(t *testing.T) {
	c := client(t)
	secretFile := filepath.Join(t.TempDir(), "secret.json")
	sink := obj{"command": []string{"sh", "-c", "cat > " + secretFile}}

	app := obj{
		"id": "app", "name": "App", "notes": "first", "deviceCodeEnabled": false, "tokenSigningAlg": "ES256",
		"callbackURLs":      []string{"https://app.test/cb", "https://app.test/cb2"},
		"isGroupRestricted": true, "allowedUserGroups": []string{"admins"},
		"accessTokenDurationMinutes": 30,
		"sink":                       sink,
	}
	desired := obj{
		"server": "ignored",
		"prune":  obj{"groups": true, "clients": true},
		"groups": []obj{
			{"name": "admins", "friendlyName": "Admins", "customClaims": obj{"role": "admin"}},
			{"name": "viewers"},
		},
		"clients": []obj{
			app,
			{"id": "cli", "name": "CLI", "isPublic": true, "callbackURLs": []string{"http://localhost:53000/"}},
			{"id": "ci", "name": "CI", "credentials": obj{"federatedIdentities": []obj{{
				"issuer": "https://token.actions.githubusercontent.com", "subject": "repo:x/y:ref:refs/heads/main",
				"jwks": "https://token.actions.githubusercontent.com/.well-known/jwks",
			}}}},
		},
	}

	t.Run("create", func(t *testing.T) {
		converge(t, c, desired, false)
		first := sunk(t, c, secretFile, "app")
		if n := len(secretsOf(live(t, c, "ci"))); n != 0 {
			t.Errorf("federated client without a sink has %d secrets, want 0", n)
		}
		os.WriteFile(secretFile+".first", []byte(first), 0o600)
	})

	t.Run("update", func(t *testing.T) {
		app["notes"] = "second"
		app["allowedUserGroups"] = []string{"admins", "viewers"}
		desired["groups"].([]obj)[0]["customClaims"] = obj{"team": "ops"}
		p := mustPlan(t, c, desired)
		if len(p.Ops) != 2 || len(p.Risky()) != 0 {
			t.Fatalf("want two safe updates, got %+v", p.Ops)
		}
		converge(t, c, desired, false)
	})

	// The group list leaves notes out, so the tool cannot send them back.
	t.Run("keeps group notes", func(t *testing.T) {
		groups, err := c.List(context.Background(), "/admin/user-groups")
		if err != nil {
			t.Fatal(err)
		}
		path := "/admin/user-groups/" + groups[0]["id"].(string)
		if err := c.Do(context.Background(), "PATCH", path, obj{"notes": "written by hand"}, nil); err != nil {
			t.Fatal(err)
		}
		desired["groups"].([]obj)[0]["friendlyName"] = "Administrators"
		converge(t, c, desired, false)
		var g obj
		if err := c.Do(context.Background(), "GET", path, nil, &g); err != nil {
			t.Fatal(err)
		}
		if g["friendlyName"] != "Administrators" || g["notes"] != "written by hand" {
			t.Fatalf("group is %v, want the new name and the old notes", g)
		}
	})

	t.Run("risky refused", func(t *testing.T) {
		app["isGroupRestricted"] = false
		app["allowedUserGroups"] = []string{}
		p := mustPlan(t, c, desired)
		err := engine.Apply(context.Background(), c, p, engine.ApplyOptions{Log: io.Discard})
		if err == nil || !strings.Contains(err.Error(), "--allow-risky") {
			t.Fatalf("want a risky refusal, got %v", err)
		}
		app["isGroupRestricted"] = true
		app["allowedUserGroups"] = []string{"admins", "viewers"}
	})

	t.Run("stale", func(t *testing.T) {
		app["notes"] = "third"
		p := mustPlan(t, c, desired)
		if err := c.Do(context.Background(), "PATCH", "/admin/clients/app", obj{"notes": "changed elsewhere"}, nil); err != nil {
			t.Fatal(err)
		}
		err := engine.Apply(context.Background(), c, p, engine.ApplyOptions{Log: io.Discard})
		if err == nil || !strings.Contains(err.Error(), "stale") {
			t.Fatalf("want a stale refusal, got %v", err)
		}
		converge(t, c, desired, false)
	})

	t.Run("rotate", func(t *testing.T) {
		p := mustPlan(t, c, desired, "clients/app")
		if len(p.Ops) != 1 || p.Ops[0].Action != "rotate" {
			t.Fatalf("want one rotation, got %+v", p.Ops)
		}
		apply(t, c, p, true)
		first, _ := os.ReadFile(secretFile + ".first")
		if second := sunk(t, c, secretFile, "app"); second == string(first) {
			t.Fatal("rotation kept the old secret")
		}
	})

	t.Run("failed sink keeps old secret", func(t *testing.T) {
		before := secretsOf(live(t, c, "app"))
		app["sink"] = obj{"command": []string{"false"}}
		p := mustPlan(t, c, desired, "clients/app")
		if err := engine.Apply(context.Background(), c, p, engine.ApplyOptions{AllowRisky: true, Log: io.Discard}); err == nil {
			t.Fatal("want the failing sink to fail the apply")
		}
		after := secretsOf(live(t, c, "app"))
		if len(after) != 1 || after[0]["id"] != before[0]["id"] {
			t.Fatalf("secrets changed from %v to %v", before, after)
		}
		app["sink"] = sink
	})

	t.Run("make confidential", func(t *testing.T) {
		cliSecret := filepath.Join(t.TempDir(), "cli.json")
		cli := desired["clients"].([]obj)[1]
		cli["isPublic"] = false
		cli["sink"] = obj{"command": []string{"sh", "-c", "cat > " + cliSecret}}
		if _, err := tryPlan(c, desired); err == nil || !strings.Contains(err.Error(), "--rotate clients/cli") {
			t.Fatalf("want a missing-secret error, got %v", err)
		}
		apply(t, c, mustPlan(t, c, desired, "clients/cli"), true)
		sunk(t, c, cliSecret, "cli")
		if p := mustPlan(t, c, desired); len(p.Ops) > 0 {
			t.Fatalf("plan after apply is not empty: %+v", p.Ops)
		}
	})

	t.Run("prune", func(t *testing.T) {
		desired["groups"] = desired["groups"].([]obj)[:1]
		app["allowedUserGroups"] = []string{"admins"}
		desired["clients"] = []obj{app}
		p := mustPlan(t, c, desired)
		if n := p.Counts()["delete"]; n != 3 {
			t.Fatalf("want 3 deletes, got %+v", p.Ops)
		}
		converge(t, c, desired, true)
	})
}
