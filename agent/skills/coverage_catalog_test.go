package skills

import (
	"strings"
	"testing"
	"unicode/utf8"
)

func TestCatalogStatsString(t *testing.T) {
	stats := CatalogStats{
		Total: 5, Included: 3, Omitted: 2, Bytes: 123,
		DescriptionsTruncated: 1, DescriptionsOmitted: 2, LocationsOmitted: 3,
	}
	got := stats.String()
	for _, want := range []string{
		"skills=5", "included=3", "omitted=2", "bytes=123",
		"desc_truncated=1", "desc_omitted=2", "locations_omitted=3",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("CatalogStats.String() = %q, missing %q", got, want)
		}
	}
}

func TestRenderCatalogShortensDescriptions(t *testing.T) {
	desc := strings.Repeat("é", 400) // 400 runes, 800 bytes
	entries := []*Entry{
		catalogEntry("alpha", desc),
		catalogEntry("beta", desc),
		catalogEntry("gamma", desc),
	}

	out, stats := RenderCatalog(entries, CatalogOptions{MaxBytes: 2200})
	if len(out) > 2200 {
		t.Fatalf("catalog = %d bytes, want <= 2200", len(out))
	}
	if !utf8.ValidString(out) {
		t.Fatal("catalog is not valid UTF-8")
	}
	if !strings.Contains(out, `truncated="descriptions"`) {
		t.Errorf("expected descriptions truncation marker:\n%s", out)
	}
	if stats.DescriptionsTruncated != len(entries) {
		t.Errorf("DescriptionsTruncated = %d, want %d (long unicode descriptions)", stats.DescriptionsTruncated, len(entries))
	}
	if stats.DescriptionsOmitted != 0 || stats.LocationsOmitted != 0 {
		t.Errorf("unexpected losses at the short-description level: %+v", stats)
	}
	if !stats.Degraded {
		t.Error("truncated descriptions should mark the catalog degraded")
	}
	if !strings.Contains(out, "…") {
		t.Errorf("expected an ellipsis from rune truncation:\n%s", out)
	}
}

func TestRenderCatalogOmitsLocations(t *testing.T) {
	entries := make([]*Entry, 0, 5)
	for i := 0; i < 5; i++ {
		entry := catalogEntry("skill-"+string(rune('a'+i)), "")
		entry.Path = "/skills/" + strings.Repeat("x", 200) + "/SKILL.md"
		entry.Spec.AllowedTools = []string{strings.Repeat("tool", 25)}
		entries = append(entries, entry)
	}

	out, stats := RenderCatalog(entries, CatalogOptions{MaxBytes: 600})
	if len(out) > 600 {
		t.Fatalf("catalog = %d bytes, want <= 600", len(out))
	}
	if !strings.Contains(out, `<available_skills truncated="details">`) {
		t.Errorf("expected details truncation marker:\n%s", out)
	}
	if strings.Contains(out, "<location>") || strings.Contains(out, "<allowed_tools>") {
		t.Errorf("details level should omit location and constraints:\n%s", out)
	}
	if stats.LocationsOmitted != len(entries) {
		t.Errorf("LocationsOmitted = %d, want %d", stats.LocationsOmitted, len(entries))
	}
	if !stats.Degraded || stats.Included != len(entries) {
		t.Errorf("stats = %+v, want all entries included but degraded", stats)
	}
}

func TestRenderCatalogAllDisabledOrNil(t *testing.T) {
	if out, stats := RenderCatalog(nil, CatalogOptions{}); out != "" || stats.Total != 0 {
		t.Errorf("nil entries = %q, %+v; want empty", out, stats)
	}
	entries := []*Entry{
		nil,
		{Name: "hidden", DisableModelInvocation: true},
	}
	out, stats := RenderCatalog(entries, CatalogOptions{MaxBytes: 100})
	if out != "" {
		t.Errorf("catalog = %q, want empty when nothing is advertisable", out)
	}
	if stats.Total != 0 || stats.Included != 0 || stats.Degraded {
		t.Errorf("stats = %+v, want zero/zero/not degraded", stats)
	}
}

func TestRenderCatalogBudgetSmallerThanWrapper(t *testing.T) {
	entries := []*Entry{catalogEntry("alpha", "Alpha."), catalogEntry("beta", "Beta.")}
	out, stats := RenderCatalog(entries, CatalogOptions{MaxBytes: 5})
	if out != "" {
		t.Fatalf("catalog = %q, want empty when the budget is tiny", out)
	}
	if stats.Included != 0 || stats.Omitted != 2 || !stats.Degraded || stats.Total != 2 {
		t.Errorf("stats = %+v, want included=0 omitted=2 degraded", stats)
	}
}

func TestRenderCatalogLevelNilEntries(t *testing.T) {
	if got := renderCatalogLevel(nil, catalogLevel{description: catalogDescriptionFull}); got != "" {
		t.Errorf("empty level = %q, want empty", got)
	}

	entry := catalogEntry("alpha", "Alpha skill.")
	got := renderCatalogLevel([]*Entry{nil, entry}, catalogLevel{description: catalogDescriptionFull})
	if !strings.Contains(got, "<name>alpha</name>") {
		t.Errorf("nil entry interrupted rendering:\n%s", got)
	}
	if strings.Count(got, "<skill>") != 1 {
		t.Errorf("nil entry should not produce a <skill> block:\n%s", got)
	}
}

func TestTruncateRunesAndUTF8Len(t *testing.T) {
	if got := truncateRunes("hello", 0); got != "hello" {
		t.Errorf("truncateRunes(max=0) = %q, want unchanged", got)
	}
	if got := truncateRunes("hello", 10); got != "hello" {
		t.Errorf("truncateRunes(short) = %q, want unchanged", got)
	}
	long := strings.Repeat("技", 10)
	if got := truncateRunes(long, 3); got != "技技技…" || !utf8.ValidString(got) {
		t.Errorf("truncateRunes(long) = %q, want first three runes plus ellipsis", got)
	}

	if got := utf8Len("hello"); got != 5 {
		t.Errorf("utf8Len(ascii) = %d, want 5", got)
	}
	if got := utf8Len("技能é"); got != 3 {
		t.Errorf("utf8Len(unicode) = %d, want 3 runes", got)
	}
}
