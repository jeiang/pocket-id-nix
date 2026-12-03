package engine

import (
	"encoding/json"
	"fmt"
	"io"
	"strings"
)

var actionMark = map[string]string{"create": "+", "update": "~", "rotate": "*", "delete": "-"}

// Render writes a readable plan. Secrets never appear in plans.
func (p *Plan) Render(w io.Writer) {
	for _, op := range p.Ops {
		fmt.Fprintf(w, "%s %s %s %s\n", actionMark[op.Action], op.Action, op.Kind, op.Title())
		switch op.Action {
		case "create":
			b, _ := json.MarshalIndent(op.Body, "      ", "  ")
			fmt.Fprintf(w, "      %s\n", b)
		case "update":
			for _, c := range op.Changes {
				fmt.Fprintf(w, "      %s: %s -> %s\n", c.Path, compact(c.Old), compact(c.New))
			}
		}
		for _, r := range op.Risky {
			fmt.Fprintf(w, "      ! %s\n", r)
		}
	}
	if len(p.Unmanaged) > 0 {
		fmt.Fprintln(w, "\nNot declared (left alone unless pruned):")
		for _, kind := range Kinds {
			var labels []string
			for _, u := range p.Unmanaged {
				if u.Kind != kind {
					continue
				}
				label := (&Op{Key: u.Key, Label: u.Label}).Title()
				if u.Protected {
					label += " (protected)"
				}
				labels = append(labels, label)
			}
			if len(labels) > 0 {
				fmt.Fprintf(w, "  %s: %s\n", kind, strings.Join(labels, ", "))
			}
		}
	}
	c := p.Counts()
	fmt.Fprintf(w, "\nPlan: %d to create, %d to update, %d secret(s) to rotate, %d to delete.\n",
		c["create"], c["update"], c["rotate"], c["delete"])
	if r := p.Risky(); len(r) > 0 {
		fmt.Fprintf(w, "%d risky change(s); apply needs --allow-risky.\n", len(r))
	}
}

func compact(v any) string {
	if v == nil {
		return "(unset)"
	}
	b, _ := json.Marshal(v)
	return string(b)
}
