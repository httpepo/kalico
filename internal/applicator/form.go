package applicator

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/go-rod/rod"
	"github.com/go-rod/rod/lib/input"
	"github.com/go-rod/rod/lib/proto"

	"github.com/httpepo/kalico/internal/textutil"
)

// Field is a form control discovered in the page.
type Field struct {
	ID           string   `json:"id"` // data-kalico-id
	Tag          string   `json:"tag"`
	Type         string   `json:"type"` // text, email, file, select, radio, checkbox, checkboxes, textarea, buttons...
	Name         string   `json:"name"`
	ElemID       string   `json:"elemId"`
	Autocomplete string   `json:"autocomplete"`
	Placeholder  string   `json:"placeholder"`
	Label        string   `json:"label"`
	Group        string   `json:"group"`
	Role         string   `json:"role"`
	Value        string   `json:"value"`
	Required     bool     `json:"required"`
	Visible      bool     `json:"visible"`
	Checked      bool     `json:"checked"`
	Combobox     bool     `json:"combobox"`
	MaxLength    int      `json:"maxLength"`
	Accept       string   `json:"accept"` // file inputs: accepted types
	Options      []Option `json:"options"`
}

// Option is a select option, a radio of a group or a button of a group.
type Option struct {
	Value string `json:"value"` // option value, or the data-kalico-id of the radio/button
	Text  string `json:"text"`
}

// Text returns everything that describes the field, for classification.
func (f Field) Text() string {
	return strings.Join([]string{f.Label, f.Group, f.Name, f.ElemID, f.Autocomplete, f.Placeholder}, " ")
}

// discoverJS lists the form controls, tagging each with data-kalico-id.
// Labels come from <label for>, aria-labelledby, aria-label, wrapping labels
// or the nearest question text of the container (React forms).
const discoverJS = `() => {
  const out = [];
  let seq = Number(document.documentElement.getAttribute('data-kalico-seq') || 0);
  const txt = (s) => (s || '').replace(/\s+/g, ' ').trim();
  // A trailing "*" marks a required question, also when screen-reader text
  // follows it ("First name* Required" on Teamtailor).
  const requiredMark = /[*✱]\s*($|required\b)/i;
  // Honeypots hide fields off-screen, at zero size, transparent or out of
  // the tab order; none of those count as visible.
  const visible = (el) => {
    if (!el || !el.isConnected) return false;
    if (el.closest('[aria-hidden="true"]')) return false;
    if (el.tagName === 'INPUT' && el.getAttribute('tabindex') === '-1') return false;
    for (let n = el; n && n !== document.body; n = n.parentElement) {
      const st = getComputedStyle(n);
      if (st.display === 'none' || st.visibility === 'hidden' || Number(st.opacity) === 0) return false;
    }
    const st = getComputedStyle(el);
    const r = el.getBoundingClientRect();
    const docW = Math.max(document.documentElement.scrollWidth, innerWidth);
    if (r.right <= 0 || r.bottom <= 0 || r.left >= docW) return false;
    const w = r.width - (parseFloat(st.paddingLeft) || 0) - (parseFloat(st.paddingRight) || 0) - (parseFloat(st.borderLeftWidth) || 0) - (parseFloat(st.borderRightWidth) || 0);
    const h = r.height - (parseFloat(st.paddingTop) || 0) - (parseFloat(st.paddingBottom) || 0) - (parseFloat(st.borderTopWidth) || 0) - (parseFloat(st.borderBottomWidth) || 0);
    return r.width > 2 && r.height > 2 && (el.tagName === 'BUTTON' || el.tagName === 'DIV' || (w > 1 && h > 1));
  };
  // near returns the question text of the closest container that holds no
  // other field (radio buttons of one group count as one field).
  const near = (el) => {
    let c = el.parentElement;
    for (let i = 0; i < 5 && c; i++, c = c.parentElement) {
      const names = new Set(Array.from(c.querySelectorAll('input:not([type=hidden]), textarea, select')).map(x => (x.type === 'radio' && x.name) ? 'r:' + x.name : x));
      if (names.size > 1) break;
      const l = c.querySelector('label, legend, [class*="label"], [class*="question"], [class*="Label"], [class*="Question"]');
      if (l && !l.contains(el) && txt(l.innerText).length > 1) return txt(l.innerText);
    }
    return '';
  };
  const labelParts = (el) => {
    const parts = [];
    if (el.labels && el.labels.length) for (const l of el.labels) parts.push(l.innerText);
    const lb = el.getAttribute('aria-labelledby');
    if (lb) for (const id of lb.split(/\s+/)) { const n = document.getElementById(id); if (n) parts.push(n.innerText); }
    if (el.getAttribute('aria-label')) parts.push(el.getAttribute('aria-label'));
    if (!parts.length) { const w = el.closest('label'); if (w) parts.push(w.innerText); }
    if (!parts.length) { const n = near(el); if (n) parts.push(n); }
    if (!parts.length && el.placeholder) parts.push(el.placeholder);
    return parts.map(txt).filter(Boolean);
  };
  const withoutRepeats = (texts) => texts.filter((t, i) => !texts.some((o, j) => j !== i && o.includes(t) && (o.length > t.length || j < i)));
  const labelOf = (el) => withoutRepeats(labelParts(el)).join(' ');
  const optionText = (el) => labelParts(el).join(' ');
  const groupOf = (el) => {
    const fs = el.closest('fieldset');
    if (fs) { const lg = fs.querySelector('legend'); if (lg) return txt(lg.innerText); }
    return near(el.closest('label') || el);
  };
  const tag = (el) => { if (!el.hasAttribute('data-kalico-id')) el.setAttribute('data-kalico-id', String(++seq)); return el.getAttribute('data-kalico-id'); };
  // Checkboxes sharing a name are one multiple-choice question (Lever "cards").
  const cbCount = {};
  for (const el of document.querySelectorAll('input[type=checkbox][name]')) cbCount[el.name] = (cbCount[el.name] || 0) + 1;
  const groupLabel = (name) => {
    const els = Array.from(document.querySelectorAll('input[type=checkbox]')).filter(e => e.name === name);
    let c = els[0].parentElement;
    for (let i = 0; i < 8 && c; i++, c = c.parentElement) {
      if (!els.every(e => c.contains(e))) continue;
      for (const l of c.querySelectorAll('legend, label, [class*="label"], [class*="question"], [class*="Label"], [class*="Question"]')) {
        if (els.some(e => l.contains(e))) continue;
        const t = txt(l.innerText); if (t.length > 1) return t;
      }
      if (Array.from(c.querySelectorAll('input:not([type=hidden]), textarea, select')).some(x => !els.includes(x))) break;
    }
    return '';
  };
  const radios = {}, checks = {};
  for (const el of document.querySelectorAll('input, textarea, select')) {
    const type = (el.tagName === 'INPUT' ? (el.getAttribute('type') || 'text') : el.tagName).toLowerCase();
    if (['hidden', 'submit', 'button', 'reset', 'image'].includes(type)) continue;
    const id = tag(el);
    const base = { id, tag: el.tagName.toLowerCase(), type, name: el.name || '', elemId: el.id || '',
      autocomplete: el.getAttribute('autocomplete') || '', placeholder: el.getAttribute('placeholder') || '',
      required: el.required || el.getAttribute('aria-required') === 'true' ||
        Array.from(el.labels || []).some(l => /required/i.test(String(l.className))),
      visible: type === 'file' ? !el.disabled : visible(el),
      value: type === 'file' ? '' : (el.value || ''), checked: !!el.checked, role: el.getAttribute('role') || '',
      maxLength: el.maxLength || -1, accept: el.getAttribute('accept') || '', options: [] };
    if (type === 'radio' && el.name) {
      const key = 'radio:' + el.name;
      if (!radios[key]) { radios[key] = { ...base, label: groupOf(el) }; out.push(radios[key]); }
      radios[key].required = radios[key].required || requiredMark.test(radios[key].label);
      const r = radios[key];
      r.options.push({ value: id, text: optionText(el) || el.value });
      r.required = r.required || base.required;
      r.visible = r.visible || visible(el) || visible(el.closest('label'));
      continue;
    }
    if (type === 'checkbox' && el.name && cbCount[el.name] > 1) {
      const key = 'checkboxes:' + el.name;
      if (!checks[key]) { checks[key] = { ...base, type: 'checkboxes', label: groupLabel(el.name) }; out.push(checks[key]); }
      checks[key].required = checks[key].required || requiredMark.test(checks[key].label);
      const g = checks[key];
      g.options.push({ value: id, text: optionText(el) || el.value });
      g.required = g.required || base.required;
      g.visible = g.visible || visible(el) || visible(el.closest('label'));
      g.checked = g.checked || base.checked;
      continue;
    }
    const f = { ...base, label: labelOf(el), group: type === 'checkbox' ? groupOf(el) : '' };
    if (type === 'checkbox') f.visible = f.visible || visible(el.closest('label'));
    if (el.tagName === 'SELECT') f.options = Array.from(el.options).map(o => ({ value: o.value, text: txt(o.text) }));
    if (f.role === 'combobox' || el.getAttribute('aria-autocomplete') || String(el.className).includes('select__input')) f.combobox = true;
    if (requiredMark.test(f.label)) f.required = true;
    out.push(f);
  }
  // Yes/No button groups (Ashby boolean questions; the value lives in a
  // hidden checkbox inside the group).
  for (const box of document.querySelectorAll('div, fieldset')) {
    const btns = Array.from(box.querySelectorAll(':scope > button')).filter(b => visible(b));
    if (btns.length !== 2 || Array.from(box.querySelectorAll('input, textarea, select')).some(visible)) continue;
    const texts = btns.map(b => txt(b.innerText).toLowerCase());
    if (!(['yes', 'sim'].includes(texts[0]) && ['no', 'não', 'nao'].includes(texts[1]))) continue;
    const label = near(box);
    let required = requiredMark.test(label);
    for (let c = box.parentElement, i = 0; c && i < 3 && !required; c = c.parentElement, i++) {
      const l = c.querySelector('label, legend, [class*="label"], [class*="title"]');
      if (l && !l.contains(box) && /required/i.test(String(l.className))) required = true;
    }
    out.push({ id: tag(box), tag: 'div', type: 'buttons', name: '', elemId: box.id || '', autocomplete: '', placeholder: '',
      required, visible: true, value: '', checked: false, role: '', maxLength: -1, label,
      group: '', options: btns.map(b => ({ value: tag(b), text: txt(b.innerText) })) });
  }
  document.documentElement.setAttribute('data-kalico-seq', String(seq));
  return JSON.stringify(out);
}`

const requiredMarkers = "*✱"

// Discover returns the form controls of the page.
func Discover(page *rod.Page) ([]Field, error) {
	res, err := page.Eval(discoverJS)
	if err != nil {
		return nil, fmt.Errorf("discover fields: %w", err)
	}
	var fields []Field
	if err := json.Unmarshal([]byte(res.Value.Str()), &fields); err != nil {
		return nil, fmt.Errorf("discover fields: %w", err)
	}
	for i := range fields {
		fields[i].Label = strings.TrimSpace(strings.TrimRight(strings.TrimSpace(fields[i].Label), requiredMarkers+" "))
	}
	return fields, nil
}

// errNoOption means the planned answer matches none of a dropdown's
// options: a content problem (the model may still choose), not a broken
// adapter.
var errNoOption = errors.New("no option matches")

func element(page *rod.Page, id string) (*rod.Element, error) {
	return page.Element(`[data-kalico-id="` + id + `"]`)
}

var errUploadRefused = errors.New("upload refused")

func uploadablePath(a Answer, dir string) (string, error) {
	if a.Source != sourceResume && a.Source != sourceCoverLetter {
		return "", fmt.Errorf("%w: only the resume and the cover letter are uploaded, not %q (source %s)", errUploadRefused, a.Value, a.Source)
	}
	path, err := pathInside(dir, a.Value)
	if err != nil {
		return "", fmt.Errorf("%w: %v", errUploadRefused, err)
	}
	return path, nil
}

func pathInside(dir, path string) (string, error) {
	if dir == "" {
		return "", errors.New("no directory to check the path against")
	}
	root, err := resolvedPath(dir)
	if err != nil {
		return "", err
	}
	resolved, err := resolvedPath(path)
	if err != nil {
		return "", err
	}
	if rel, err := filepath.Rel(root, resolved); err != nil || rel == "." || !filepath.IsLocal(rel) {
		return "", fmt.Errorf("%s is not inside %s", path, dir)
	}
	return resolved, nil
}

func resolvedPath(path string) (string, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	return filepath.EvalSymlinks(abs)
}

// Fill performs one planned answer. A file input only receives the resume
// copy, from inside uploadDir.
func Fill(ctx context.Context, page *rod.Page, h Human, a Answer, uploadDir string) error {
	f := a.Field
	switch {
	case f.Type == "file":
		path, err := uploadablePath(a, uploadDir)
		if err != nil {
			return err
		}
		el, err := element(page, f.ID)
		if err != nil {
			return err
		}
		return el.SetFiles([]string{path})
	case f.Type == "select" || f.Tag == "select":
		opt, ok := ChooseOption(f.Options, a.Value)
		if !ok {
			return fmt.Errorf("%q: %w %q", f.Label, errNoOption, a.Value)
		}
		el, err := element(page, f.ID)
		if err != nil {
			return err
		}
		_, err = el.Eval(`(v) => { this.value = v; this.dispatchEvent(new Event('input', {bubbles: true}));
			this.dispatchEvent(new Event('change', {bubbles: true})); }`, opt.Value)
		return err
	case f.Type == "radio" || f.Type == "buttons":
		opt, ok := ChooseOption(f.Options, a.Value)
		if !ok {
			return fmt.Errorf("%q: %w %q", f.Label, errNoOption, a.Value)
		}
		el, err := element(page, opt.Value)
		if err != nil {
			return err
		}
		return clickLikeUser(el)
	case f.Type == "checkboxes":
		opt, ok := ChooseOption(f.Options, a.Value)
		if !ok {
			return fmt.Errorf("%q: %w %q", f.Label, errNoOption, a.Value)
		}
		el, err := element(page, opt.Value)
		if err != nil {
			return err
		}
		if v, err := el.Property("checked"); err == nil && v.Bool() {
			return nil
		}
		return clickLikeUser(el)
	case f.Type == "checkbox":
		if f.Checked == truthy(a.Value) {
			return nil
		}
		el, err := element(page, f.ID)
		if err != nil {
			return err
		}
		return clickLikeUser(el)
	case f.Combobox && Classify(f) == KindSchool:
		return fillSchool(ctx, page, h, f, a.Value)
	case f.Combobox:
		return fillCombobox(ctx, page, h, f, a.Value)
	default:
		el, err := element(page, f.ID)
		if err != nil {
			return err
		}
		if err := h.Type(ctx, page, el, a.Value); err != nil {
			return err
		}
		if Classify(f) == KindLocation {
			return chooseSuggestion(ctx, page, h, el, a.Value)
		}
		return nil
	}
}

// chooseSuggestion completes a location typeahead (Lever's .dropdown-location,
// Google Places, plain role="option" lists): pick the suggestion matching the
// typed location; when the full text finds nothing, search the city alone.
// Fields without suggestions keep the typed text.
func chooseSuggestion(ctx context.Context, page *rod.Page, h Human, el *rod.Element, value string) error {
	city, _, _ := strings.Cut(value, ",")
	city = strings.TrimSpace(city)
	pick := func(opts []Option) (bool, error) {
		if o, ok := ChooseOption(opts, value); ok {
			return true, pickOption(ctx, page, o)
		}
		q := " " + textutil.Normalize(city) + " "
		for _, o := range opts {
			if strings.Contains(" "+textutil.Normalize(o.Text)+" ", q) {
				return true, pickOption(ctx, page, o)
			}
		}
		return false, nil
	}
	if ok, err := pick(visibleOptions(ctx, page, 4*time.Second)); ok || err != nil {
		return err
	}
	if city == "" || city == strings.TrimSpace(value) {
		return nil
	}
	if err := h.Type(ctx, page, el, city); err != nil {
		return err
	}
	if ok, err := pick(visibleOptions(ctx, page, 4*time.Second)); ok || err != nil {
		return err
	}
	return h.Type(ctx, page, el, value) // no suggestions: a free-text field
}

func clickLikeUser(el *rod.Element) error {
	if err := el.ScrollIntoView(); err != nil {
		return err
	}
	if err := el.Click(proto.InputMouseButtonLeft, 1); err != nil {
		// covered by a styled label: click through JS instead
		_, jerr := el.Eval(`() => this.click()`)
		return jerr
	}
	return nil
}

// optionsJS lists the visible options of the open dropdown (role="option",
// or React-Select class names), tagging each with data-kalico-opt.
const optionsJS = `() => {
  const vis = (el) => { const r = el.getBoundingClientRect(); const st = getComputedStyle(el);
    return r.width > 0 && r.height > 0 && st.visibility !== 'hidden' && st.display !== 'none'; };
  let els = Array.from(document.querySelectorAll('[role="option"]'));
  if (!els.some(vis)) els = Array.from(document.querySelectorAll('[class*="select__option"], [class*="-option"], .dropdown-location, .pac-item, [class*="suggestion-item"], [class*="autocomplete"] li'));
  let n = Number(document.documentElement.getAttribute('data-kalico-optseq') || 0);
  const out = [];
  for (const el of els) {
    const cls = String(el.className || '');
    const text = (el.innerText || el.textContent || '').replace(/\s+/g, ' ').trim();
    if (!vis(el) || el.getAttribute('aria-disabled') === 'true' || /notice|no-options/.test(cls) || !text ||
        /^(no options|no results|loading)/i.test(text)) continue;
    if (!el.hasAttribute('data-kalico-opt')) el.setAttribute('data-kalico-opt', String(++n));
    out.push({ value: el.getAttribute('data-kalico-opt'), text });
  }
  document.documentElement.setAttribute('data-kalico-optseq', String(n));
  return JSON.stringify(out);
}`

// visibleOptions polls the open dropdown for up to wait (async searches).
func visibleOptions(ctx context.Context, page *rod.Page, wait time.Duration) []Option {
	deadline := time.Now().Add(wait)
	for {
		if res, err := page.Eval(optionsJS); err == nil {
			var opts []Option
			if json.Unmarshal([]byte(res.Value.Str()), &opts) == nil && len(opts) > 0 {
				return opts
			}
		}
		if time.Now().After(deadline) || ctx.Err() != nil {
			return nil
		}
		sleep(ctx, 150*time.Millisecond)
	}
}

// pickOption clicks an option listed by visibleOptions.
func pickOption(ctx context.Context, page *rod.Page, o Option) error {
	el, err := page.Element(`[data-kalico-opt="` + o.Value + `"]`)
	if err != nil {
		return err
	}
	if err := clickLikeUser(el); err != nil {
		return err
	}
	sleep(ctx, 200*time.Millisecond)
	return nil
}

// fillCombobox answers a searchable dropdown (React-Select, role="combobox")
// like a person: open it and click the matching option; when the list is
// empty or long, type a query (for locations, just the city) and choose
// among the suggestions.
func fillCombobox(ctx context.Context, page *rod.Page, h Human, f Field, value string) error {
	el, err := element(page, f.ID)
	if err != nil {
		return err
	}
	if err := clickLikeUser(el); err != nil {
		return err
	}
	sleep(ctx, 250*time.Millisecond)
	if o, ok := ChooseOption(visibleOptions(ctx, page, 1200*time.Millisecond), value); ok {
		return pickOption(ctx, page, o)
	}
	query := strings.TrimSpace(value)
	if Classify(f) == KindLocation {
		query, _, _ = strings.Cut(query, ",") // "Curitiba, PR, Brazil" → "Curitiba"
		query = strings.TrimSpace(query)
	}
	if err := h.Type(ctx, page, el, query); err != nil {
		return err
	}
	sleep(ctx, 300*time.Millisecond)
	opts := visibleOptions(ctx, page, 5*time.Second)
	if o, ok := ChooseOption(opts, value); ok {
		return pickOption(ctx, page, o)
	}
	if q := textutil.Normalize(query); q != "" {
		for _, o := range opts { // location suggestions: "Curitiba, State of Paraná, Brazil"
			if strings.Contains(" "+textutil.Normalize(o.Text)+" ", " "+q+" ") {
				return pickOption(ctx, page, o)
			}
		}
	}
	page.Keyboard.Type(input.Escape)
	return fmt.Errorf("%q: %w %q (%d options)", f.Label, errNoOption, value, len(opts))
}

const otherSchool = "Other"

func fillSchool(ctx context.Context, page *rod.Page, h Human, f Field, school string) error {
	el, err := element(page, f.ID)
	if err != nil {
		return err
	}
	for _, query := range []string{withoutAbbreviation(school), otherSchool} {
		if err := h.Type(ctx, page, el, query); err != nil {
			return err
		}
		sleep(ctx, 300*time.Millisecond)
		if o, ok := chooseSchool(visibleOptions(ctx, page, 5*time.Second), school); ok {
			return pickOption(ctx, page, o)
		}
	}
	page.Keyboard.Type(input.Escape)
	return fmt.Errorf("%q: %w %q nor %q", f.Label, errNoOption, school, otherSchool)
}

func chooseSchool(opts []Option, school string) (Option, bool) {
	for _, name := range []string{school, otherSchool} {
		for _, o := range opts {
			if sameSchool(o.Text, name) {
				return o, true
			}
		}
	}
	return Option{}, false
}

func sameSchool(option, school string) bool {
	o, s := textutil.Normalize(option), textutil.Normalize(school)
	return o == s || o == textutil.Normalize(withoutAbbreviation(school)) || textutil.Normalize(withoutAbbreviation(option)) == s
}

func withoutAbbreviation(name string) string {
	name = strings.TrimSpace(name)
	if i := strings.LastIndex(name, " ("); i > 0 && strings.HasSuffix(name, ")") {
		return strings.TrimSpace(name[:i])
	}
	return name
}

// ProbeOptions opens a dropdown to read its options for the model, then
// closes it again.
func ProbeOptions(ctx context.Context, page *rod.Page, f Field) []Option {
	el, err := element(page, f.ID)
	if err != nil || clickLikeUser(el) != nil {
		return nil
	}
	sleep(ctx, 250*time.Millisecond)
	opts := visibleOptions(ctx, page, 1200*time.Millisecond)
	page.Keyboard.Type(input.Escape)
	sleep(ctx, 150*time.Millisecond)
	return opts
}

func truthy(v string) bool {
	switch textutil.Normalize(v) {
	case "yes", "true", "1", "checked", "sim", "on", "agree", "i agree":
		return true
	}
	return false
}

// ChooseOption picks the option matching an answer: exact text, then
// containment, then yes/no and decline semantics.
func ChooseOption(opts []Option, answer string) (Option, bool) {
	a := textutil.Normalize(answer)
	var usable []Option
	for _, o := range opts {
		if t := textutil.Normalize(o.Text); t != "" && !strings.HasPrefix(t, "select") && t != "please select" && t != "choose" {
			usable = append(usable, o)
		}
	}
	for _, o := range usable {
		if textutil.Normalize(o.Text) == a || textutil.Normalize(o.Value) == a {
			return o, true
		}
	}
	if a != "" {
		for _, o := range usable {
			t := " " + textutil.Normalize(o.Text) + " "
			if strings.Contains(t, " "+a+" ") || strings.Contains(" "+a+" ", t) {
				return o, true
			}
		}
	}
	switch {
	case isYes(a):
		for _, o := range usable {
			if isYes(firstWord(o.Text)) {
				return o, true
			}
		}
	case isNo(a):
		for _, o := range usable {
			if isNo(firstWord(o.Text)) {
				return o, true
			}
		}
	case a == "decline":
		for _, o := range usable {
			t := textutil.Normalize(o.Text)
			for _, p := range declinePhrases {
				if strings.Contains(t, p) {
					return o, true
				}
			}
		}
		return Option{}, false
	}
	if o, ok := numericOption(usable, answer); ok {
		return o, true
	}
	return fuzzyOption(usable, a)
}

var (
	leadingNumber = regexp.MustCompile(`^\s*(\d+(?:\.\d+)?)\b`)
	rangeRe       = regexp.MustCompile(`(\d+(?:\.\d+)?)\s*(?:-|–|—|to|a|ate)\s*(\d+(?:\.\d+)?)`)
	atLeastRe     = regexp.MustCompile(`(\d+(?:\.\d+)?)\s*(?:\+|or more|plus|ou mais)|(?:more than|over|above|mais de)\s*(\d+(?:\.\d+)?)`)
	belowRe       = regexp.MustCompile(`(?:less than|under|below|fewer than|menos de)\s*(\d+(?:\.\d+)?)`)
)

// numericOption maps a number ("8", "8 years") to a range option ("6-10",
// "5+", "More than 7", "Less than 2").
func numericOption(opts []Option, a string) (Option, bool) {
	m := leadingNumber.FindStringSubmatch(a)
	if m == nil {
		return Option{}, false
	}
	n, _ := strconv.ParseFloat(m[1], 64)
	num := func(s string) float64 { v, _ := strconv.ParseFloat(s, 64); return v }
	for _, o := range opts {
		t := strings.ToLower(textutil.Fold(o.Text))
		if r := rangeRe.FindStringSubmatch(t); r != nil {
			if n >= num(r[1]) && n <= num(r[2]) {
				return o, true
			}
			continue
		}
		if r := atLeastRe.FindStringSubmatch(t); r != nil {
			if (r[1] != "" && n >= num(r[1])) || (r[2] != "" && n > num(r[2])) {
				return o, true
			}
			continue
		}
		if r := belowRe.FindStringSubmatch(t); r != nil {
			if n < num(r[1]) {
				return o, true
			}
			continue
		}
		if f := strings.Fields(textutil.Normalize(t)); len(f) > 0 && f[0] == m[1] {
			return o, true
		}
	}
	return Option{}, false
}

var optionStopwords = map[string]bool{"the": true, "a": true, "an": true, "of": true, "to": true, "in": true,
	"on": true, "for": true, "my": true, "your": true, "our": true, "i": true, "am": true, "is": true, "and": true,
	"or": true, "page": true, "via": true, "from": true, "de": true, "do": true, "da": true}

// fuzzyOption picks the option sharing the most meaningful words with the
// answer ("Company careers page" → "Company Website"), when the overlap is
// clear enough.
func fuzzyOption(opts []Option, a string) (Option, bool) {
	words := func(s string) map[string]bool {
		out := map[string]bool{}
		for _, w := range strings.Fields(textutil.Normalize(s)) {
			if !optionStopwords[w] && len(w) > 1 {
				out[w] = true
			}
		}
		return out
	}
	aw := words(a)
	best, bestScore := Option{}, 0.0
	for _, o := range opts {
		ow := words(o.Text)
		inter, long := 0, false
		for w := range aw {
			if ow[w] {
				inter++
				long = long || len(w) >= 3
			}
		}
		if inter == 0 || !long {
			continue
		}
		if score := float64(inter) / float64(len(aw)+len(ow)-inter); score > bestScore {
			best, bestScore = o, score
		}
	}
	return best, bestScore >= 0.25
}

var declinePhrases = []string{"decline", "prefer not", "don t wish", "do not wish", "not wish to", "rather not",
	"choose not", "not to answer", "not to disclose", "not specified", "prefiro nao", "nao quero responder",
	"nao desejo", "nao informar", "nao declarar"}

func firstWord(s string) string {
	f := strings.Fields(textutil.Normalize(s))
	if len(f) == 0 {
		return ""
	}
	return f[0]
}

func isYes(s string) bool { s = textutil.Normalize(s); return s == "yes" || s == "sim" || s == "true" }
func isNo(s string) bool  { s = textutil.Normalize(s); return s == "no" || s == "nao" || s == "false" }
