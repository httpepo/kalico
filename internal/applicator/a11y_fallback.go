package applicator

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/go-rod/rod"
	"github.com/go-rod/rod/lib/proto"

	"github.com/httpepo/kalico/internal/config"
	"github.com/httpepo/kalico/internal/matcher"
	"github.com/httpepo/kalico/internal/textutil"
)

// AXField is the clean description of an unknown field sent to the model,
// built from Chrome's Accessibility Tree (Accessibility.getFullAXTree)
// instead of raw HTML.
type AXField struct {
	ID       string   `json:"id"`
	Role     string   `json:"role"`
	Name     string   `json:"name"`
	Required bool     `json:"required"`
	Options  []string `json:"options,omitempty"`
}

// AXAnswer is the model's answer for one field.
type AXAnswer struct {
	ID         string  `json:"id"`
	Value      string  `json:"value"`
	Confidence float64 `json:"confidence"`
}

// accessibleFields enriches unknown fields with the accessible name and role
// Chrome computed for them.
func accessibleFields(page *rod.Page, fields []Field) []AXField {
	tree, err := proto.AccessibilityGetFullAXTree{}.Call(page)
	byBackend := map[proto.DOMBackendNodeID]*proto.AccessibilityAXNode{}
	if err == nil {
		for _, n := range tree.Nodes {
			if n.BackendDOMNodeID != 0 && !n.Ignored {
				byBackend[n.BackendDOMNodeID] = n
			}
		}
	}
	out := make([]AXField, 0, len(fields))
	for _, f := range fields {
		ax := AXField{ID: f.ID, Role: f.Type, Name: f.Label, Required: f.Required}
		if el, err := element(page, f.ID); err == nil {
			if node, err := el.Describe(0, false); err == nil {
				if n := byBackend[node.BackendNodeID]; n != nil {
					if n.Name != nil && strings.TrimSpace(n.Name.Value.Str()) != "" {
						ax.Name = strings.TrimSpace(n.Name.Value.Str())
					}
					if n.Role != nil {
						ax.Role = n.Role.Value.Str()
					}
				}
			}
		}
		if f.Group != "" && !strings.Contains(ax.Name, f.Group) {
			ax.Name = strings.TrimSpace(f.Group + " — " + ax.Name)
		}
		for _, o := range f.Options {
			if t := strings.TrimSpace(o.Text); t != "" {
				ax.Options = append(ax.Options, t)
			}
		}
		out = append(out, ax)
	}
	return out
}

var answersSchema = json.RawMessage(`{
  "type": "object",
  "properties": {"answers": {"type": "array", "items": {"type": "object",
    "properties": {"id": {"type": "string"}, "value": {"type": "string"}, "confidence": {"type": "number", "minimum": 0, "maximum": 1}},
    "required": ["id", "value", "confidence"]}}},
  "required": ["answers"]
}`)

// FallbackAnswerer fills unknown fields with the local model.
type FallbackAnswerer struct {
	LLM      matcher.TwoStepLLM
	CV       *config.MasterCV
	QA       *config.QAMemory
	Ontology *matcher.Ontology
}

// Answer asks the model for every field and applies the deterministic
// checks: choices must match an option and free text may not mention
// technologies absent from master_cv.yaml (those answers get confidence 0).
func (fa *FallbackAnswerer) Answer(ctx context.Context, jobTitle, company string, fields []AXField) ([]AXAnswer, error) {
	if fa == nil || fa.LLM == nil {
		return nil, fmt.Errorf("no model available for unknown fields")
	}
	payload, _ := json.MarshalIndent(fields, "", "  ")
	saved := fa.QA.For(company)
	var qa strings.Builder
	if saved != nil {
		for _, a := range saved.Answers {
			fmt.Fprintf(&qa, "- %s: %s\n", strings.Join(a.Patterns, " / "), a.Answer)
		}
	}
	prompt := "CANDIDATE PROFILE:\n" + matcher.ProfileText(fa.CV, saved) + "\nSAVED ANSWERS:\n" + qa.String() +
		"\nJOB: " + jobTitle + " at " + company + "\n\nFORM FIELDS (JSON):\n" + string(payload) + `

For each field, reason about the value the candidate should enter, using only the profile and saved answers.
For fields with options, choose one option and copy it exactly. Never invent employers, skills, numbers or
credentials. When the profile does not answer a field, say so and give confidence 0. Give a confidence
between 0 and 1 for every field.`
	var out struct {
		Answers []AXAnswer `json:"answers"`
	}
	system := "You fill job application forms on behalf of the candidate, truthfully and only from the given profile."
	if _, err := fa.LLM.TwoStep(ctx, system, prompt, answersSchema, &out); err != nil {
		return nil, err
	}
	byID := map[string]AXField{}
	for _, f := range fields {
		byID[f.ID] = f
	}
	cand := matcher.CandidateSkills(fa.Ontology, fa.CV)
	for i := range out.Answers {
		a := &out.Answers[i]
		f, ok := byID[a.ID]
		if !ok || strings.TrimSpace(a.Value) == "" {
			a.Confidence = 0
			continue
		}
		if len(f.Options) > 0 {
			opts := make([]Option, len(f.Options))
			for k, t := range f.Options {
				opts[k] = Option{Value: t, Text: t}
			}
			if _, ok := ChooseOption(opts, a.Value); !ok {
				a.Confidence = 0
			}
			continue
		}
		for skill := range fa.Ontology.Extract(a.Value) {
			if !cand[skill] {
				a.Confidence = 0 // the answer claims a technology not in the CV
			}
		}
		a.Value = textutil.Truncate(a.Value, 2000)
	}
	return out.Answers, nil
}
