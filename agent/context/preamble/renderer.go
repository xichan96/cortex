// Package preamble assembles the per-turn text that precedes the user's
// message: workspace instructions, execution-plane notes and the attached
// context items. It also provides the generic `/skill:name` command expansion
// and the round-input ordering helper.
//
// All user-visible wording comes from Renderer. The mechanism deliberately
// ships no product copy, so hosts can match their own language and UI.
package preamble

// Renderer localizes the preamble blocks. The zero value is valid and yields
// neutral English defaults; a host overrides only the fields it cares about.
type Renderer struct {
	Header    string
	Footer    string
	Truncated string

	FileHeading       func(ref string) string
	FileUnavailable   string
	SkillHeading      func(name string) string
	SkillAvailable    string
	SkillUnavailable  string
	ResearchHeading   func(title string) string
	ReferenceHeading  func(title string) string
	ReferenceAttached string
	ReferenceFailed   func(reason string) string
}

func (r Renderer) withDefaults() Renderer {
	if r.Header == "" {
		r.Header = "【Context attached by the user】\n" +
			"The following material was attached by the user; prefer it when answering and do not repeat it verbatim.\n"
	}
	if r.Footer == "" {
		r.Footer = "\n【End of attachments】\n\n"
	}
	if r.Truncated == "" {
		r.Truncated = "\n（Attachment budget exceeded; remaining items were omitted.）\n"
	}
	if r.FileHeading == nil {
		r.FileHeading = func(ref string) string { return "\n### File: " + ref + "\n" }
	}
	if r.FileUnavailable == "" {
		r.FileUnavailable = "（read failed, empty directory, or file not found）\n"
	}
	if r.SkillHeading == nil {
		r.SkillHeading = func(name string) string { return "\n### Skill: " + name + "\n" }
	}
	if r.SkillAvailable == "" {
		r.SkillAvailable = "（this skill is fixed for this session; call the skill tool to load its body when needed）\n"
	}
	if r.SkillUnavailable == "" {
		r.SkillUnavailable = "（skill not found; call the skill tool to pick from the available catalog when needed）\n"
	}
	if r.ResearchHeading == nil {
		r.ResearchHeading = func(title string) string { return "\n### Research: " + title + "\n" }
	}
	if r.ReferenceHeading == nil {
		r.ReferenceHeading = func(title string) string { return "\n### Reference: " + title + "\n" }
	}
	if r.ReferenceAttached == "" {
		r.ReferenceAttached = "（image attached to this turn）\n"
	}
	if r.ReferenceFailed == nil {
		r.ReferenceFailed = func(reason string) string { return "（image not attached: " + reason + "）\n" }
	}
	return r
}
