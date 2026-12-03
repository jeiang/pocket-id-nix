package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"slices"
	"strings"

	"github.com/jeiang/pocket-id-nix/internal/pidapi"
)

// ApplyOptions control apply.
type ApplyOptions struct {
	AllowRisky bool
	Log        io.Writer
}

// Apply makes the changes in p. It refuses a plan whose objects changed on
// the server since the plan was made, and stops at the first failure.
func Apply(ctx context.Context, c *pidapi.Client, p *Plan, opts ApplyOptions) error {
	if r := p.Risky(); len(r) > 0 && !opts.AllowRisky {
		return fmt.Errorf("plan has risky changes; rerun with --allow-risky to make them:\n  %s", strings.Join(r, "\n  "))
	}
	snap, err := Fetch(ctx, c)
	if err != nil {
		return err
	}
	if err := checkStale(snap, p); err != nil {
		return err
	}
	a := &applier{c: c, snap: snap, createdGroups: map[string]string{}}
	for i := range p.Ops {
		op := &p.Ops[i]
		if err := a.do(ctx, op); err != nil {
			return fmt.Errorf("%s %s %s: %w (%d of %d changes made)", op.Action, op.Kind, op.Title(), err, i, len(p.Ops))
		}
		fmt.Fprintf(opts.Log, "%s %s %s\n", pastTense[op.Action], op.Kind, op.Title())
	}
	return nil
}

var pastTense = map[string]string{"create": "created", "update": "updated", "rotate": "rotated secret of", "delete": "deleted"}

func checkStale(snap *Snapshot, p *Plan) error {
	var stale []string
	for _, op := range p.Ops {
		if !slices.Contains(Kinds, op.Kind) {
			return fmt.Errorf("plan has unknown kind %q", op.Kind)
		}
		if op.Action == "create" {
			if len(snap.find(op.Kind, op.Key)) > 0 {
				stale = append(stale, fmt.Sprintf("%s %s now exists", op.Kind, quote(op.Key)))
			}
			continue
		}
		switch o := snap.byID(op.Kind, op.LiveID); {
		case o == nil:
			stale = append(stale, fmt.Sprintf("%s %s no longer exists", op.Kind, quote(op.Key)))
		case o.Hash != op.Hash:
			stale = append(stale, fmt.Sprintf("%s %s changed on the server", op.Kind, quote(op.Key)))
		}
	}
	if len(stale) > 0 {
		return fmt.Errorf("plan is stale, make a new plan:\n  %s", strings.Join(slices.Compact(stale), "\n  "))
	}
	return nil
}

type applier struct {
	c             *pidapi.Client
	snap          *Snapshot
	createdGroups map[string]string // name -> id
}

func (a *applier) do(ctx context.Context, op *Op) error {
	switch op.Kind + "/" + op.Action {
	case "groups/create":
		var resp Doc
		if err := a.c.Do(ctx, "POST", "/user-groups", groupBody(op.Body), &resp); err != nil {
			return err
		}
		id := str(resp["id"])
		a.createdGroups[op.Key] = id
		if _, ok := op.Body["customClaims"]; ok {
			return a.putClaims(ctx, id, op.Body)
		}
		return nil
	case "groups/update":
		if changed(op, "name", "friendlyName") {
			if err := a.c.Do(ctx, "PUT", "/user-groups/"+op.LiveID, groupBody(op.Body), nil); err != nil {
				return err
			}
		}
		if changed(op, "customClaims") {
			return a.putClaims(ctx, op.LiveID, op.Body)
		}
		return nil
	case "groups/delete":
		return a.c.Do(ctx, "DELETE", "/user-groups/"+op.LiveID, nil, nil)
	case "clients/create":
		return a.createClient(ctx, op)
	case "clients/update":
		if changed(op, slices.DeleteFunc(slices.Clone(clientFields), func(f string) bool { return f == "allowedUserGroups" })...) {
			live := a.snap.byID(Clients, op.LiveID)
			if err := a.c.Do(ctx, "PUT", "/oidc/clients/"+op.LiveID, clientBody(op.Body, live.Raw), nil); err != nil {
				return err
			}
		}
		if boolOf(op.Body["isGroupRestricted"]) && changed(op, "allowedUserGroups", "isGroupRestricted") {
			return a.putAllowedGroups(ctx, op.LiveID, op.Body)
		}
		return nil
	case "clients/rotate":
		return a.rotate(ctx, op)
	case "clients/delete":
		return a.c.Do(ctx, "DELETE", "/oidc/clients/"+op.LiveID, nil, nil)
	}
	return fmt.Errorf("unknown change %s %s", op.Action, op.Kind)
}

// clientFields are the top-level fields of a client view.
var clientFields = append(append([]string{"credentials"}, clientScalars...), clientLists...)

// changed reports whether any change of op is at or below one of fields.
func changed(op *Op, fields ...string) bool {
	for _, c := range op.Changes {
		top, _, _ := strings.Cut(c.Path, ".")
		if slices.Contains(fields, top) {
			return true
		}
	}
	return false
}

func groupBody(d Doc) Doc {
	return Doc{"name": d["name"], "friendlyName": d["friendlyName"]}
}

func (a *applier) putClaims(ctx context.Context, id string, d Doc) error {
	claims, _ := d["customClaims"].(map[string]any)
	keys := make([]string, 0, len(claims))
	for k := range claims {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	body := make([]any, 0, len(keys))
	for _, k := range keys {
		body = append(body, Doc{"key": k, "value": claims[k]})
	}
	return a.c.Do(ctx, "PUT", "/custom-claims/user-group/"+id, body, nil)
}

// clientBody is the create or update request for a client. Pocket ID resets
// omitted fields, so the logo flags are sent back as they are live.
func clientBody(d Doc, live Doc) Doc {
	out := Doc{}
	for _, f := range append(slices.Clone(clientScalars), "callbackURLs", "logoutCallbackURLs") {
		if v, ok := d[f]; ok && v != nil {
			out[f] = v
		}
	}
	creds, _ := d["credentials"].(map[string]any)
	fed, _ := creds["federatedIdentities"].([]any)
	if fed == nil {
		fed = []any{}
	}
	out["credentials"] = Doc{"federatedIdentities": fed}
	out["hasLogo"] = boolOf(live["hasLogo"])
	out["hasDarkLogo"] = boolOf(live["hasDarkLogo"])
	return out
}

func (a *applier) putAllowedGroups(ctx context.Context, clientID string, d Doc) error {
	ids := []any{}
	for _, name := range stringsOf(d["allowedUserGroups"]) {
		id, err := a.groupID(name)
		if err != nil {
			return err
		}
		ids = append(ids, id)
	}
	return a.c.Do(ctx, "PUT", "/oidc/clients/"+clientID+"/allowed-user-groups", Doc{"userGroupIds": ids}, nil)
}

func (a *applier) groupID(name string) (string, error) {
	if id, ok := a.createdGroups[name]; ok {
		return id, nil
	}
	live := a.snap.find(Groups, name)
	if len(live) != 1 {
		return "", fmt.Errorf("group %q: %d live groups have this name", name, len(live))
	}
	return live[0].ID, nil
}

func (a *applier) createClient(ctx context.Context, op *Op) error {
	body := clientBody(op.Body, nil)
	body["id"] = op.Key
	var resp Doc
	if err := a.c.Do(ctx, "POST", "/oidc/clients", body, &resp); err != nil {
		return err
	}
	if !boolOf(op.Body["isPublic"]) {
		created, _ := resp["createdSecret"].(map[string]any)
		secretsPath := "/oidc/clients/" + op.Key + "/secrets"
		switch {
		case op.Body["sink"] != nil:
			if created == nil {
				if err := a.c.Do(ctx, "POST", secretsPath, Doc{}, &created); err != nil {
					return a.undoClient(ctx, op.Key, err)
				}
			}
			if err := runSink(ctx, op.Body["sink"], str(created["secret"])); err != nil {
				return a.undoClient(ctx, op.Key, fmt.Errorf("sink: %w", err))
			}
		case created != nil:
			// A federated client without a sink: no unrecorded secret may stay valid.
			if err := a.c.Do(ctx, "DELETE", secretsPath+"/"+str(created["id"]), nil, nil); err != nil {
				return a.undoClient(ctx, op.Key, err)
			}
		}
	}
	if boolOf(op.Body["isGroupRestricted"]) && len(stringsOf(op.Body["allowedUserGroups"])) > 0 {
		return a.putAllowedGroups(ctx, op.Key, op.Body)
	}
	return nil
}

// undoClient deletes a client whose secret could not be recorded.
func (a *applier) undoClient(ctx context.Context, id string, cause error) error {
	if err := a.c.Do(ctx, "DELETE", "/oidc/clients/"+id, nil, nil); err != nil {
		return errors.Join(cause, fmt.Errorf("delete new client %s: %w", id, err))
	}
	return fmt.Errorf("%w (new client deleted)", cause)
}

// rotate creates a secret, hands it to the sink, then deletes the old ones.
// If the sink fails, the new secret is deleted and the old ones stay.
func (a *applier) rotate(ctx context.Context, op *Op) error {
	path := "/oidc/clients/" + op.LiveID + "/secrets"
	var created Doc
	if err := a.c.Do(ctx, "POST", path, Doc{}, &created); err != nil {
		return err
	}
	if err := runSink(ctx, op.Body["sink"], str(created["secret"])); err != nil {
		if delErr := a.c.Do(ctx, "DELETE", path+"/"+str(created["id"]), nil, nil); delErr != nil {
			return errors.Join(fmt.Errorf("sink: %w", err), fmt.Errorf("delete new secret: %w", delErr))
		}
		return fmt.Errorf("sink: %w (new secret deleted, old secrets kept)", err)
	}
	for _, id := range op.OldSecrets {
		if err := a.c.Do(ctx, "DELETE", path+"/"+id, nil, nil); err != nil {
			return fmt.Errorf("new secret recorded; delete old secret %s: %w", id, err)
		}
	}
	return nil
}

func runSink(ctx context.Context, sink any, value string) error {
	m, _ := sink.(map[string]any)
	l, _ := m["command"].([]any)
	if len(l) == 0 {
		return errors.New("no sink command configured")
	}
	if value == "" {
		return errors.New("the server returned no secret")
	}
	argv := make([]string, len(l))
	for i, e := range l {
		argv[i] = str(e)
	}
	input := []byte(value)
	if str(m["format"]) != "raw" {
		input, _ = json.Marshal(value)
	}
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.Stdin = bytes.NewReader(input)
	var out bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &out
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("%s: %w: %s", argv[0], err, strings.TrimSpace(out.String()))
	}
	return nil
}
