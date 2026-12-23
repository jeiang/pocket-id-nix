package engine

import (
	"bytes"
	"encoding/json"
	"fmt"
	"slices"
	"sort"
	"strings"
)

// Desired is the declared state, as produced by the Nix module.
type Desired struct {
	Server  string
	Prune   map[string]bool
	Objects map[string][]Doc
}

// ParseDesired reads the desired-state JSON.
func ParseDesired(data []byte) (*Desired, error) {
	var raw map[string]any
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	if err := dec.Decode(&raw); err != nil {
		return nil, fmt.Errorf("parse desired state: %w", err)
	}
	d := &Desired{Prune: map[string]bool{}, Objects: map[string][]Doc{}}
	for key, v := range raw {
		switch key {
		case "server":
			d.Server = str(v)
		case "prune":
			m, _ := v.(map[string]any)
			for kind, b := range m {
				if !slices.Contains(Kinds, kind) {
					return nil, fmt.Errorf("prune: unknown kind %q", kind)
				}
				d.Prune[kind] = boolOf(b)
			}
		case Groups, Clients:
			l, ok := v.([]any)
			if !ok {
				return nil, fmt.Errorf("%s: expected a list", key)
			}
			for i, e := range l {
				m, ok := e.(map[string]any)
				if !ok {
					return nil, fmt.Errorf("%s[%d]: expected an object", key, i)
				}
				d.Objects[key] = append(d.Objects[key], m)
			}
		default:
			return nil, fmt.Errorf("unknown key %q", key)
		}
	}
	return d, nil
}

// keyOf is the identity of a declared object: a group's name, a client's ID.
func keyOf(kind string, d Doc) string {
	if kind == Groups {
		return str(d["name"])
	}
	return str(d["id"])
}

// Op is one change to make.
type Op struct {
	Kind   string `json:"kind"`
	Key    string `json:"key"`
	Action string `json:"action"` // create, update, rotate, delete
	LiveID string `json:"live_id,omitempty"`
	Hash   string `json:"live_hash,omitempty"`
	// Body is the full desired object (groups referenced by name) and, for
	// creates and rotations, its sink.
	Body    Doc      `json:"body,omitempty"`
	Changes []Change `json:"changes,omitempty"`
	Risky   []string `json:"risky,omitempty"`
	Label   string   `json:"label,omitempty"`
	// OldSecrets are the client secret IDs a rotation deletes.
	OldSecrets []string `json:"old_secrets,omitempty"`
}

// Unmanaged is a live object with no declaration.
type Unmanaged struct {
	Kind      string `json:"kind"`
	Key       string `json:"key"`
	Label     string `json:"label,omitempty"`
	Protected bool   `json:"protected,omitempty"`
}

// Plan is the set of changes from live to desired state.
type Plan struct {
	Server    string      `json:"server"`
	Version   string      `json:"pocket_id_version"`
	Ops       []Op        `json:"ops"`
	Unmanaged []Unmanaged `json:"unmanaged"`
}

// MakePlan compares desired state with a live snapshot. rotate holds
// "clients/ID" entries whose secret is replaced.
func MakePlan(snap *Snapshot, want *Desired, rotate map[string]bool) (*Plan, error) {
	var errs []string
	errs = append(errs, checkRefs(snap, want)...)
	byKind := map[string][]Op{}
	var deletes []Op
	p := &Plan{}
	for _, kind := range Kinds {
		ops, dels, unmanaged, kindErrs := planKind(kind, snap, want)
		byKind[kind] = ops
		deletes = append(dels, deletes...) // clients before the groups they reference
		p.Unmanaged = append(p.Unmanaged, unmanaged...)
		errs = append(errs, kindErrs...)
	}
	rotates, rotErrs := planRotations(snap, want, rotate)
	errs = append(errs, rotErrs...)
	errs = append(errs, checkSecretless(snap, byKind[Clients], rotate)...)
	if len(errs) > 0 {
		sort.Strings(errs)
		return nil, fmt.Errorf("invalid desired state:\n  %s", strings.Join(errs, "\n  "))
	}
	p.Ops = append(append(append(byKind[Groups], byKind[Clients]...), rotates...), deletes...)
	return p, nil
}

func planKind(kind string, snap *Snapshot, want *Desired) (ops, deletes []Op, unmanaged []Unmanaged, errs []string) {
	declared := map[string]bool{}
	for _, d := range want.Objects[kind] {
		key := keyOf(kind, d)
		if key == "" {
			errs = append(errs, fmt.Sprintf("%s: object without a %s", kind, map[string]string{Groups: "name", Clients: "id"}[kind]))
			continue
		}
		if declared[key] {
			errs = append(errs, fmt.Sprintf("%s %q: declared twice", kind, key))
			continue
		}
		declared[key] = true
		fail := func(e string) { errs = append(errs, fmt.Sprintf("%s %q: %s", kind, key, e)) }
		matches := snap.find(kind, key)
		switch {
		case len(matches) > 1:
			fail(fmt.Sprintf("%d live objects share this key; delete the extras", len(matches)))
		case len(matches) == 0:
			op, opErrs := createOp(kind, key, d)
			for _, e := range opErrs {
				fail(e)
			}
			ops = append(ops, op)
		default:
			op, ok, opErrs := updateOp(kind, matches[0], d)
			for _, e := range opErrs {
				fail(e)
			}
			if ok && matches[0].Protected {
				fail("Pocket ID refuses to change it (synced from LDAP or a client metadata document)")
			}
			if ok {
				ops = append(ops, op)
			}
		}
	}
	for _, o := range snap.Objects[kind] {
		if declared[o.Key] {
			continue
		}
		unmanaged = append(unmanaged, Unmanaged{Kind: kind, Key: o.Key, Label: labelOf(kind, o.View), Protected: o.Protected})
		if want.Prune[kind] && !o.Protected {
			deletes = append(deletes, Op{
				Kind: kind, Key: o.Key, Label: labelOf(kind, o.View), Action: "delete", LiveID: o.ID, Hash: o.Hash,
				Risky: []string{"deletes " + strings.TrimSuffix(kind, "s") + " " + quote(o.Key)},
			})
		}
	}
	sort.Slice(unmanaged, func(i, j int) bool { return unmanaged[i].Key < unmanaged[j].Key })
	sort.Slice(deletes, func(i, j int) bool { return deletes[i].Key < deletes[j].Key })
	return ops, deletes, unmanaged, errs
}

func labelOf(kind string, view Doc) string {
	if kind == Clients {
		return str(view["name"])
	}
	return ""
}

// declaredView is a declaration without its desired-only keys.
func declaredView(d Doc) Doc {
	out := deepCopy(d).(map[string]any)
	delete(out, "sink")
	return out
}

// canon sorts the client lists whose order does not matter.
func canon(kind string, d Doc) Doc {
	if kind == Clients {
		for _, f := range clientLists {
			if v, ok := d[f]; ok {
				d[f] = sortedList(v)
			}
		}
	}
	return d
}

func createOp(kind, key string, d Doc) (Op, []string) {
	body := canon(kind, deepCopy(d).(map[string]any))
	var errs []string
	switch kind {
	case Groups:
		if body["friendlyName"] == nil {
			body["friendlyName"] = key
		}
	case Clients:
		if str(body["name"]) == "" {
			errs = append(errs, "creating it needs a name")
		}
		errs = append(errs, checkClient(body, d)...)
		if !boolOf(body["isPublic"]) && body["sink"] == nil && !hasFederated(body) {
			errs = append(errs, "creating a confidential client needs a sink (its secret is shown only once)")
		}
	}
	return Op{Kind: kind, Key: key, Label: labelOf(kind, body), Action: "create", Body: body}, errs
}

func hasFederated(d Doc) bool {
	c, _ := d["credentials"].(map[string]any)
	l, _ := c["federatedIdentities"].([]any)
	return len(l) > 0
}

// merged is the live view with the declaration on top. Declared custom claims
// replace the live set.
func merged(kind string, live, want Doc) Doc {
	m := overlay(live, want).(map[string]any)
	if c, ok := want["customClaims"]; ok {
		m["customClaims"] = c
	}
	return canon(kind, m)
}

func updateOp(kind string, o *LiveObj, d Doc) (Op, bool, []string) {
	m := merged(kind, o.View, declaredView(d))
	changes := diff("", o.View, m)
	if len(changes) == 0 {
		return Op{}, false, nil
	}
	op := Op{Kind: kind, Key: o.Key, Label: labelOf(kind, m), Action: "update", LiveID: o.ID, Hash: o.Hash, Body: m, Changes: changes}
	var errs []string
	if kind == Clients {
		errs = checkClient(m, d)
		op.Risky = clientRisks(o.View, m)
	}
	return op, true, errs
}

// checkClient rejects declarations Pocket ID would silently override.
func checkClient(m, d Doc) []string {
	var errs []string
	if boolOf(m["isPublic"]) && d["pkceEnabled"] == false {
		errs = append(errs, "public clients always use PKCE; set pkceEnabled = true or leave it unset")
	}
	if len(stringsOf(m["allowedUserGroups"])) > 0 && !boolOf(m["isGroupRestricted"]) {
		errs = append(errs, "allowedUserGroups needs isGroupRestricted = true (Pocket ID clears them otherwise)")
	}
	return errs
}

// clientRisks lists changes that widen who can sign in through a client.
func clientRisks(live, m Doc) []string {
	var out []string
	if boolOf(live["isGroupRestricted"]) && !boolOf(m["isGroupRestricted"]) {
		out = append(out, "turns off the group restriction: every user may sign in")
	}
	if !boolOf(live["isPublic"]) && boolOf(m["isPublic"]) {
		out = append(out, "makes the client public: no secret is needed to use it")
	}
	if boolOf(live["disabled"]) && !boolOf(m["disabled"]) {
		out = append(out, "turns a disabled client back on")
	}
	old := stringsOf(live["callbackURLs"])
	var added []string
	for _, u := range stringsOf(m["callbackURLs"]) {
		if !slices.Contains(old, u) {
			added = append(added, u)
		}
	}
	if len(added) > 0 {
		out = append(out, "adds callback URLs: "+strings.Join(added, ", "))
	}
	return out
}

func planRotations(snap *Snapshot, want *Desired, rotate map[string]bool) ([]Op, []string) {
	var ops []Op
	var errs []string
	keys := make([]string, 0, len(rotate))
	for k := range rotate {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, r := range keys {
		kind, id, _ := strings.Cut(r, "/")
		if kind != Clients {
			errs = append(errs, fmt.Sprintf("--rotate %s: only clients/ID can be rotated", r))
			continue
		}
		var d Doc
		for _, c := range want.Objects[Clients] {
			if keyOf(Clients, c) == id {
				d = c
			}
		}
		live := snap.find(Clients, id)
		switch {
		case d == nil:
			errs = append(errs, fmt.Sprintf("--rotate %s: client is not declared", r))
		case len(live) != 1:
			errs = append(errs, fmt.Sprintf("--rotate %s: client does not exist yet (creating it makes a secret)", r))
		case boolOf(merged(Clients, live[0].View, declaredView(d))["isPublic"]):
			errs = append(errs, fmt.Sprintf("--rotate %s: public clients have no secret", r))
		case d["sink"] == nil:
			errs = append(errs, fmt.Sprintf("--rotate %s: rotating needs a sink (the new secret is shown only once)", r))
		default:
			o := live[0]
			ops = append(ops, Op{
				Kind: Clients, Key: id, Label: labelOf(Clients, o.View), Action: "rotate", LiveID: o.ID, Hash: o.Hash,
				Body: Doc{"sink": d["sink"]}, OldSecrets: o.Secrets,
				Risky: []string{fmt.Sprintf("replaces the client secret (%d old secret(s) deleted)", len(o.Secrets))},
			})
		}
	}
	return ops, errs
}

// checkSecretless rejects making a client confidential while it has no
// secret to authenticate with, unless the plan rotates one in.
func checkSecretless(snap *Snapshot, ops []Op, rotate map[string]bool) []string {
	var errs []string
	for _, op := range ops {
		if op.Action != "update" || boolOf(op.Body["isPublic"]) || hasFederated(op.Body) || rotate[Clients+"/"+op.Key] {
			continue
		}
		if o := snap.byID(Clients, op.LiveID); boolOf(o.View["isPublic"]) && o.ActiveSecrets == 0 {
			errs = append(errs, fmt.Sprintf("clients %q: a confidential client needs a secret; plan with --rotate clients/%s (and a sink)", op.Key, op.Key))
		}
	}
	return errs
}

// checkRefs verifies that every group a declared client allows (declared, or
// live when undeclared) exists live or is declared, and is not about to be pruned.
func checkRefs(snap *Snapshot, want *Desired) []string {
	declared := map[string]bool{}
	for _, g := range want.Objects[Groups] {
		declared[keyOf(Groups, g)] = true
	}
	var errs []string
	for _, c := range want.Objects[Clients] {
		groups, declaredGroups := c["allowedUserGroups"]
		if live := snap.find(Clients, keyOf(Clients, c)); !declaredGroups && len(live) == 1 {
			groups = live[0].View["allowedUserGroups"]
		}
		for _, name := range stringsOf(groups) {
			if declared[name] {
				continue
			}
			live := snap.find(Groups, name)
			switch {
			case len(live) == 0:
				errs = append(errs, fmt.Sprintf("clients %q: references unknown group %q", keyOf(Clients, c), name))
			case len(live) > 1:
				errs = append(errs, fmt.Sprintf("clients %q: group %q is ambiguous (%d live groups share the name)", keyOf(Clients, c), name, len(live)))
			case want.Prune[Groups] && !live[0].Protected:
				errs = append(errs, fmt.Sprintf("clients %q: references group %q, which prune.groups deletes; declare it", keyOf(Clients, c), name))
			}
		}
	}
	return errs
}

// Title is the quoted key, followed by the label when there is one.
func (op *Op) Title() string {
	if op.Label != "" && op.Label != op.Key {
		return quote(op.Key) + " (" + op.Label + ")"
	}
	return quote(op.Key)
}

// Risky lists the risky reasons in the plan.
func (p *Plan) Risky() []string {
	var out []string
	for _, op := range p.Ops {
		for _, r := range op.Risky {
			out = append(out, fmt.Sprintf("%s %s: %s", op.Kind, op.Title(), r))
		}
	}
	return out
}

// Counts returns the number of ops per action.
func (p *Plan) Counts() map[string]int {
	c := map[string]int{}
	for _, op := range p.Ops {
		c[op.Action]++
	}
	return c
}
