// Package skills loads and indexes file-system skills and their prompts.
package skills

import (
	"fmt"
	"strings"
)

const (
	// DefaultCatalogMaxBytes caps the model-visible skill catalog. Codex uses
	// an 8KB prompt budget for the same metadata; keeping the same order of
	// magnitude prevents a large skill root from crowding out the task.
	DefaultCatalogMaxBytes = 8 << 10

	// catalogShortDescriptionRunes is the first degradation step: descriptions
	// stay useful for routing but no longer dominate the budget.
	catalogShortDescriptionRunes = 256
)

// CatalogOptions controls how the model-visible skill catalog is rendered.
// The zero value renders every advertisable skill in full.
type CatalogOptions struct {
	// MaxBytes caps the rendered catalog in bytes. <= 0 means unlimited.
	//
	// Degradation order when over budget:
	//   1. truncate each description to catalogShortDescriptionRunes
	//   2. drop descriptions
	//   3. drop allowed-tools/paths details
	//   4. drop locations (name only)
	//   5. omit trailing skills and report the omitted count
	MaxBytes int
}

// CatalogStats describes what the renderer had to drop. Hosts can log or
// surface it; Degraded is true for any loss of information.
type CatalogStats struct {
	Total                 int
	Included              int
	Omitted               int
	Bytes                 int
	DescriptionsTruncated int
	DescriptionsOmitted   int
	LocationsOmitted      int
	Degraded              bool
}

func (s CatalogStats) String() string {
	return fmt.Sprintf("skills=%d included=%d omitted=%d bytes=%d desc_truncated=%d desc_omitted=%d locations_omitted=%d",
		s.Total, s.Included, s.Omitted, s.Bytes, s.DescriptionsTruncated,
		s.DescriptionsOmitted, s.LocationsOmitted)
}

// RenderCatalog renders the advertisable skills as the <available_skills>
// block, degrading details until the result fits opts.MaxBytes.
//
// The root element carries a truncated attribute when anything was dropped so
// the model can tell a complete catalog from a partial one instead of assuming
// an omitted skill does not exist.
func RenderCatalog(entries []*Entry, opts CatalogOptions) (string, CatalogStats) {
	advertisable := make([]*Entry, 0, len(entries))
	for _, entry := range entries {
		if entry != nil && !entry.DisableModelInvocation {
			advertisable = append(advertisable, entry)
		}
	}

	stats := CatalogStats{Total: len(advertisable)}
	if len(advertisable) == 0 {
		return "", stats
	}

	levels := []catalogLevel{
		{truncated: "", description: catalogDescriptionFull},
		{truncated: `truncated="descriptions"`, description: catalogDescriptionShort},
		{truncated: `truncated="descriptions"`, description: catalogDescriptionNone},
		{truncated: `truncated="details"`, description: catalogDescriptionNone, omitConstraints: true},
		{truncated: `truncated="details"`, description: catalogDescriptionNone, omitLocation: true, omitConstraints: true},
	}

	for _, level := range levels {
		rendered := renderCatalogLevel(advertisable, level)
		if opts.MaxBytes <= 0 || len(rendered) <= opts.MaxBytes {
			stats = statsForLevel(advertisable, level, rendered)
			return rendered, stats
		}
	}

	// Even name-only does not fit: include as many leading skills as the budget
	// allows and report the rest as omitted. Preserve discovery order so the
	// own/high-priority roots survive first.
	nameOnly := catalogLevel{truncated: `truncated="entries"`, description: catalogDescriptionNone, omitLocation: true, omitConstraints: true}
	for included := len(advertisable) - 1; included >= 0; included-- {
		level := nameOnly
		level.omitted = len(advertisable) - included
		rendered := renderCatalogLevel(advertisable[:included], level)
		if opts.MaxBytes <= 0 || len(rendered) <= opts.MaxBytes {
			stats = statsForLevel(advertisable[:included], level, rendered)
			stats.Total = len(advertisable)
			stats.Omitted = level.omitted
			stats.Degraded = true
			return rendered, stats
		}
	}

	// The budget is smaller than the wrapper itself.
	stats.Included = 0
	stats.Omitted = len(advertisable)
	stats.Degraded = true
	return "", stats
}

type catalogDescriptionMode int

const (
	catalogDescriptionFull catalogDescriptionMode = iota
	catalogDescriptionShort
	catalogDescriptionNone
)

// catalogLevel is one degradation step. truncated is the root attribute value
// (empty for a complete catalog); omitted is only used by the final partial
// rendering.
type catalogLevel struct {
	truncated       string
	description     catalogDescriptionMode
	omitLocation    bool
	omitConstraints bool
	omitted         int
}

// renderCatalogLevel renders entries at one degradation level. It is also the
// implementation behind FormatAvailableSkillsDetailed (which uses the full
// level with no budget), keeping the two formatters byte-identical.
func renderCatalogLevel(entries []*Entry, level catalogLevel) string {
	if len(entries) == 0 && level.omitted == 0 {
		return ""
	}

	var b strings.Builder
	b.WriteString("<available_skills")
	if level.truncated != "" {
		fmt.Fprintf(&b, " %s", level.truncated)
	}
	if level.omitted > 0 {
		fmt.Fprintf(&b, ` omitted="%d"`, level.omitted)
	}
	b.WriteString(">\n")

	for _, entry := range entries {
		if entry == nil {
			continue
		}
		b.WriteString("  <skill>\n")
		fmt.Fprintf(&b, "    <name>%s</name>\n", escapeSkillXML(entry.Name))
		switch level.description {
		case catalogDescriptionFull:
			fmt.Fprintf(&b, "    <description>%s</description>\n", escapeSkillXML(entry.Description))
		case catalogDescriptionShort:
			fmt.Fprintf(&b, "    <description>%s</description>\n", escapeSkillXML(truncateRunes(entry.Description, catalogShortDescriptionRunes)))
		}
		if !level.omitLocation {
			fmt.Fprintf(&b, "    <location>%s</location>\n", escapeSkillXML(entry.Path))
		}
		if !level.omitConstraints {
			if tools := entry.AllowedTools(); len(tools) > 0 {
				fmt.Fprintf(&b, "    <allowed_tools>%s</allowed_tools>\n", escapeSkillXML(strings.Join(tools, ", ")))
			}
			if paths := entry.Paths(); len(paths) > 0 {
				fmt.Fprintf(&b, "    <paths>%s</paths>\n", escapeSkillXML(strings.Join(paths, ", ")))
			}
		}
		b.WriteString("  </skill>\n")
	}

	b.WriteString("</available_skills>")
	return b.String()
}

func statsForLevel(entries []*Entry, level catalogLevel, rendered string) CatalogStats {
	stats := CatalogStats{
		Total:    len(entries),
		Included: len(entries),
		Bytes:    len(rendered),
	}
	switch level.description {
	case catalogDescriptionShort:
		for _, entry := range entries {
			if utf8Len(entry.Description) > catalogShortDescriptionRunes {
				stats.DescriptionsTruncated++
			}
		}
	case catalogDescriptionNone:
		for _, entry := range entries {
			if entry.Description != "" {
				stats.DescriptionsOmitted++
			}
		}
	}
	if level.omitLocation {
		for _, entry := range entries {
			if entry.Path != "" {
				stats.LocationsOmitted++
			}
		}
	}
	stats.Degraded = level.truncated != "" || stats.DescriptionsTruncated > 0 ||
		stats.DescriptionsOmitted > 0 || stats.LocationsOmitted > 0
	return stats
}

func truncateRunes(s string, max int) string {
	if max <= 0 {
		return s
	}
	runes := []rune(s)
	if len(runes) <= max {
		return s
	}
	return string(runes[:max]) + "…"
}

func utf8Len(s string) int {
	// Descriptions are small (spec max 1024 runes); rune counting is cheap and
	// avoids importing unicode/utf8 only for this.
	return len([]rune(s))
}
