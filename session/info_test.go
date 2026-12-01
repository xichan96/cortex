package session

import "testing"

func TestInfoLifecycle(t *testing.T) {
	info := NewInfo("id-1", "title")
	if info.ID != "id-1" || info.Title != "title" {
		t.Fatalf("info = %+v", info)
	}
	if info.Time.Created == 0 || info.Time.Updated == 0 {
		t.Fatalf("timestamps not set: %+v", info.Time)
	}
	firstUpdate := info.Time.Updated

	info.SetTitle("renamed")
	if info.Title != "renamed" {
		t.Errorf("Title = %q", info.Title)
	}
	if info.Time.Updated < firstUpdate {
		t.Errorf("SetTitle did not touch Updated: %d < %d", info.Time.Updated, firstUpdate)
	}

	info.SetSummary(3, 2, 1, "diff")
	if info.Summary == nil || info.Summary.Additions != 3 || info.Summary.Deletions != 2 ||
		info.Summary.Files != 1 || info.Summary.Diffs != "diff" {
		t.Errorf("Summary = %+v", info.Summary)
	}

	info.Archive()
	if info.Time.Archived == 0 {
		t.Error("Archive did not set the archived timestamp")
	}

	info.Touch()
	if info.UpdatedAt.IsZero() {
		t.Error("Touch did not set UpdatedAt")
	}
}
