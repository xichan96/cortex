package skills

import (
	"fmt"
	"strings"
	"testing"
	"unicode/utf8"
)

func catalogEntry(name, description string) *Entry {
	return &Entry{
		Name:        name,
		Description: description,
		Path:        "/skills/" + name + "/SKILL.md",
		BaseDir:     "/skills/" + name,
		Spec:        &Spec{Name: name, Description: description},
	}
}

func TestRenderCatalogUnlimitedKeepsEverything(t *testing.T) {
	entries := []*Entry{
		catalogEntry("alpha", "Alpha skill."),
		catalogEntry("beta", "Beta skill."),
	}
	out, stats := RenderCatalog(entries, CatalogOptions{})
	for _, want := range []string{`<available_skills>`, "<name>alpha</name>", "<description>Alpha skill.</description>", "<location>/skills/beta/SKILL.md</location>"} {
		if !strings.Contains(out, want) {
			t.Errorf("catalog missing %q:\n%s", want, out)
		}
	}
	if stats.Degraded || stats.Total != 2 || stats.Included != 2 || stats.Omitted != 0 {
		t.Errorf("stats = %+v, want full 2/2", stats)
	}
	if strings.Contains(out, "truncated=") {
		t.Errorf("unlimited catalog must not report truncation:\n%s", out)
	}
}

func TestRenderCatalogDegradesDescriptionsFirst(t *testing.T) {
	desc := strings.Repeat("d", 500)
	entries := make([]*Entry, 0, 6)
	for i := 0; i < 6; i++ {
		entries = append(entries, catalogEntry(fmt.Sprintf("skill-%02d", i), desc))
	}
	out, stats := RenderCatalog(entries, CatalogOptions{MaxBytes: 1200})
	if len(out) > 1200 {
		t.Fatalf("catalog = %d bytes, want <= 1200", len(out))
	}
	if !strings.Contains(out, `truncated="descriptions"`) {
		t.Errorf("expected descriptions degradation:\n%s", out)
	}
	for _, entry := range entries {
		if !strings.Contains(out, "<name>"+entry.Name+"</name>") {
			t.Errorf("name %q dropped at description level", entry.Name)
		}
	}
	if !stats.Degraded || stats.DescriptionsTruncated == 0 && stats.DescriptionsOmitted == 0 {
		t.Errorf("stats = %+v, want description degradation", stats)
	}
}

func TestRenderCatalogManySkillsFitsBudget(t *testing.T) {
	entries := make([]*Entry, 0, 121)
	for i := 0; i < 121; i++ {
		entries = append(entries, catalogEntry(fmt.Sprintf("skill-%03d", i), strings.Repeat("x", 900)))
	}
	out, stats := RenderCatalog(entries, CatalogOptions{MaxBytes: DefaultCatalogMaxBytes})
	if len(out) > DefaultCatalogMaxBytes {
		t.Fatalf("catalog = %d bytes, want <= %d", len(out), DefaultCatalogMaxBytes)
	}
	if stats.Total != 121 || stats.Included != 121 || stats.Omitted != 0 {
		t.Fatalf("stats = %+v, want all 121 included", stats)
	}
	for _, entry := range entries {
		if !strings.Contains(out, "<name>"+entry.Name+"</name>") {
			t.Errorf("name %q missing from budgeted catalog", entry.Name)
		}
	}
	if !stats.Degraded {
		t.Error("121 long descriptions should degrade")
	}
}

func TestRenderCatalogOmitsTrailingEntries(t *testing.T) {
	entries := make([]*Entry, 0, 40)
	for i := 0; i < 40; i++ {
		name := fmt.Sprintf("skill-%02d-%s", i, strings.Repeat("n", 80))
		entries = append(entries, catalogEntry(name, ""))
	}
	out, stats := RenderCatalog(entries, CatalogOptions{MaxBytes: 1200})
	if len(out) > 1200 {
		t.Fatalf("catalog = %d bytes, want <= 1200", len(out))
	}
	if stats.Omitted == 0 {
		t.Fatalf("expected omitted entries, stats=%+v", stats)
	}
	if !strings.Contains(out, `truncated="entries"`) || !strings.Contains(out, `omitted="`) {
		t.Errorf("expected omitted notice:\n%s", out)
	}
	if stats.Included+stats.Omitted != stats.Total {
		t.Errorf("included+omitted = %d, total = %d", stats.Included+stats.Omitted, stats.Total)
	}
}

func TestRenderCatalogTruncatesDescriptionOnRuneBoundary(t *testing.T) {
	long := strings.Repeat("技能说明", 200)
	entries := []*Entry{catalogEntry("alpha", long)}
	out, stats := RenderCatalog(entries, CatalogOptions{MaxBytes: 420})
	if !utf8.ValidString(out) {
		t.Fatal("catalog is not valid UTF-8")
	}
	if stats.DescriptionsTruncated == 0 && stats.DescriptionsOmitted == 0 {
		t.Errorf("expected description truncation, stats=%+v", stats)
	}
	if !strings.Contains(out, "…") && !strings.Contains(out, `truncated="descriptions"`) {
		t.Errorf("expected truncation marker:\n%s", out)
	}
}

func TestFormatAvailableSkillsDetailedStillFull(t *testing.T) {
	entries := []*Entry{
		{
			Name:        "alpha",
			Description: "Alpha skill.",
			Path:        "/skills/alpha/SKILL.md",
			Spec: &Spec{
				Name:         "alpha",
				Description:  "Alpha skill.",
				AllowedTools: []string{"Read", "Grep"},
				Cortex:       CortexMetadata{Paths: []string{"src/**"}},
			},
		},
	}
	out := FormatAvailableSkillsDetailed(entries)
	for _, want := range []string{"<description>Alpha skill.</description>", "<allowed_tools>Read, Grep</allowed_tools>", "<paths>src/**</paths>"} {
		if !strings.Contains(out, want) {
			t.Errorf("detailed catalog missing %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "truncated=") {
		t.Errorf("unbudgeted detailed catalog must not be truncated:\n%s", out)
	}
}
