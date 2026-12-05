package loom

import (
	"sort"

	"github.com/heedle-ai/draft/registry"
	"github.com/heedle-ai/pirn"
	"github.com/heedle-ai/sley"
	"github.com/heedle-ai/treadle"
)

// The front door offers the skills that fit (roadmap 12.4). A worker with
// many approved skills doesn't send Claude all of them with every request:
// past MaxOfferedSkills, the request goes with the ones that match it best
// and every built-in command, and the proposal says which were offered.

// MaxOfferedSkills is how many skills a front-door request is sent with at
// most. With this many or fewer, every skill is sent, as before.
const MaxOfferedSkills = 30

// offerSkills is cmds as a request is sent them: all of them while reg has
// at most MaxOfferedSkills skills among them (then offered is nil, and the
// listing is exactly what it always was); otherwise every command that
// isn't a skill and the MaxOfferedSkills skills whose name and description
// match text best (sley.Rank; equal ones, and those matching nothing, by
// name), in cmds' order, with offered naming those skills. A skill is a
// command reg runs as treadle's skill step. text is what Claude is sent
// besides: the request and the conversation so far.
func offerSkills(reg *registry.Registry, cmds []Command, text string) (out []Command, offered []string) {
	isSkill := func(c Command) bool {
		spec, ok := reg.Lookup(c.Name)
		return ok && spec.AgentID == treadle.ActivityName
	}
	var docs []sley.Doc
	for _, c := range cmds {
		if isSkill(c) {
			docs = append(docs, sley.Doc{ID: c.Name, Text: c.Name + "\n" + c.About})
		}
	}
	if len(docs) <= MaxOfferedSkills {
		return cmds, nil
	}
	// Best first; then the rest by name, to make up the number. Too many
	// or too much to rank (sley.ErrTooBig) is the first ones by name.
	chosen := map[string]bool{}
	hits, _ := sley.Rank(text, docs, MaxOfferedSkills)
	for _, h := range hits {
		chosen[h.ID] = true
	}
	names := make([]string, len(docs))
	for i, d := range docs {
		names[i] = d.ID
	}
	sort.Strings(names)
	for _, n := range names {
		if len(chosen) >= MaxOfferedSkills {
			break
		}
		chosen[n] = true
	}
	for _, c := range cmds {
		if !isSkill(c) {
			out = append(out, c)
		} else if chosen[c.Name] {
			out = append(out, c)
			offered = append(offered, c.Name)
		}
	}
	return out, offered
}

// conversationOf is the conversation source among sources, as sent, or "".
func conversationOf(sources []pirn.Source) string {
	for _, s := range sources {
		if s.ID == "conversation" {
			return s.Text
		}
	}
	return ""
}
