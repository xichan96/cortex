package conversation

import (
	"reflect"
	"testing"
)

func snapshotStrPtr(s string) *string { return &s }

func TestBuildContextSnapshotEmpty(t *testing.T) {
	snap := BuildContextSnapshot(ContextSnapshotInput{WorkspacePath: "/ws/s1"})
	if snap.Workspace.Path != "/ws/s1" {
		t.Fatalf("workspace = %q", snap.Workspace.Path)
	}
	if snap.Workspace.RecentFiles == nil || snap.Folders == nil || snap.Skills == nil ||
		snap.References == nil || snap.Research == nil || snap.Agents == nil {
		t.Fatalf("slices must be non-nil: %+v", snap)
	}
	if snap.Usage.ContextLimit != contextDefaultLimit || snap.Usage.ContextEstimate != 0 ||
		snap.Usage.EstimateMethod != contextEstimateMethod ||
		snap.Usage.ContextLimitSource != contextLimitSource || snap.Usage.MessageCount != 0 {
		t.Fatalf("usage = %+v", snap.Usage)
	}
}

func TestBuildContextSnapshotWorkspaceAndTools(t *testing.T) {
	tool := func(name, args string) MessagePart {
		return MessagePart{Type: PartTypeToolCall, Content: name, Args: snapshotStrPtr(args)}
	}
	input := ContextSnapshotInput{
		WorkspacePath: "/ws/s1",
		TurnMessages: []ContextSnapshotMessage{{
			ID: "m1", Role: "assistant", CreatedAt: 1000,
			Parts: []MessagePart{
				tool("read_file", `{"path":"/ws/s1/a/b.go"}`),
				tool("Glob", `{"path":"/ws/s1/src"}`),
				tool("grep", `{"pattern":"needle"}`),
			},
		}},
	}
	snap := BuildContextSnapshot(input)

	if !reflect.DeepEqual(snap.Workspace.RecentFiles, []string{"needle", "src", "a/b.go"}) {
		t.Fatalf("recent files = %v", snap.Workspace.RecentFiles)
	}
	wantFolders := []AgentContextFolder{{Path: "src", Files: 0}, {Path: "a", Files: 1}}
	if !reflect.DeepEqual(snap.Folders, wantFolders) {
		t.Fatalf("folders = %+v, want %+v", snap.Folders, wantFolders)
	}
}

func TestBuildContextSnapshotSkills(t *testing.T) {
	input := ContextSnapshotInput{
		TurnMessages: []ContextSnapshotMessage{
			{ID: "u1", Role: "user", Parts: []MessagePart{
				{Type: PartTypeText, Content: "/skill:review please"},
			}},
			{ID: "a1", Role: "assistant", Parts: []MessagePart{{
				Type: PartTypeToolCall, Content: "skill",
				Args: snapshotStrPtr(`{"skill_name":"review"}`),
			}}},
			{ID: "a2", Role: "assistant", Parts: []MessagePart{{
				Type: PartTypeToolCall, Content: "skill",
				Result: snapshotStrPtr(`Skill: docs`),
			}}},
		},
	}
	snap := BuildContextSnapshot(input)
	// Explicit /skill: commands are collected in order before tool calls; tool
	// calls are then walked newest-first, so review is recorded first.
	want := []AgentContextSkill{{Name: "review", Used: true}, {Name: "docs", Used: true}}
	if !reflect.DeepEqual(snap.Skills, want) {
		t.Fatalf("skills = %+v, want %+v", snap.Skills, want)
	}
}

func TestBuildContextSnapshotImageReferences(t *testing.T) {
	input := ContextSnapshotInput{
		TurnMessages: []ContextSnapshotMessage{{
			ID: "m1",
			Parts: []MessagePart{
				{Idx: 0, Type: PartTypeImage, Content: "data:image/png;base64,aa"},
				{Idx: 2, Type: PartTypeImage, Content: "data:image/png;base64,bb"},
			},
		}},
	}
	snap := BuildContextSnapshot(input)
	want := []AgentContextReference{
		{Type: "image", MessageID: "m1", PartIdx: 2},
		{Type: "image", MessageID: "m1", PartIdx: 0},
	}
	if !reflect.DeepEqual(snap.References, want) {
		t.Fatalf("references = %+v, want %+v", snap.References, want)
	}
	if snap.Usage.ContextEstimate != 2*imageEstimateTokens {
		t.Fatalf("estimate = %d, want %d", snap.Usage.ContextEstimate, 2*imageEstimateTokens)
	}
}

func TestBuildContextSnapshotResearch(t *testing.T) {
	input := ContextSnapshotInput{
		TurnMessages: []ContextSnapshotMessage{{
			ID: "m1",
			Parts: []MessagePart{{
				Type:    PartTypeToolCall,
				Content: "web_search",
				Args:    snapshotStrPtr(`{"query":"golang"}`),
				Result:  snapshotStrPtr(`{"title":"Exa","output":"# Results\nhttps://example.com/x\nbody text"}`),
			}},
		}},
	}
	snap := BuildContextSnapshot(input)
	if len(snap.Research) != 1 {
		t.Fatalf("research = %+v", snap.Research)
	}
	got := snap.Research[0]
	if got.Title != "Results" || got.URL != "https://example.com/x" {
		t.Fatalf("research = %+v", got)
	}
}

func TestBuildContextSnapshotAgentCardsMerge(t *testing.T) {
	input := ContextSnapshotInput{
		TurnMessages: []ContextSnapshotMessage{
			{
				ID: "spawn", Role: "assistant", CreatedAt: 1000,
				Parts: []MessagePart{{
					Type: PartTypeToolCall, Content: "spawn_agent",
					Args:   snapshotStrPtr(`{"agent":"explorer"}`),
					Result: snapshotStrPtr(`{"task_id":"t1","status":"running"}`),
				}},
			},
			{
				ID: "wait", Role: "assistant", CreatedAt: 2000,
				Parts: []MessagePart{{
					Type: PartTypeToolCall, Content: "wait_agent",
					Args:   snapshotStrPtr(`{"task_id":"t1"}`),
					Result: snapshotStrPtr(`{"status":"completed"}`),
				}},
			},
		},
	}
	snap := BuildContextSnapshot(input)
	if len(snap.Agents) != 1 {
		t.Fatalf("agents = %+v", snap.Agents)
	}
	got := snap.Agents[0]
	if got.TaskID != "t1" || got.Role != "explorer" || got.Status != "done" || got.StartedAt != 1000 {
		t.Fatalf("agent = %+v", got)
	}
}

func TestEstimateContextTokens(t *testing.T) {
	tests := []struct {
		name     string
		messages []ContextSnapshotMessage
		want     int64
	}{
		{
			name:     "empty",
			messages: nil,
			want:     0,
		},
		{
			name: "ascii rounds down per message window",
			messages: []ContextSnapshotMessage{{
				Parts: []MessagePart{{Type: PartTypeText, Content: "abcdefgh"}}, // 8/4 = 2
			}},
			want: 2,
		},
		{
			name: "non ascii counts per rune",
			messages: []ContextSnapshotMessage{{
				Parts: []MessagePart{{Type: PartTypeText, Content: "中文"}}, // 2 runes * 2
			}},
			want: 4,
		},
		{
			name: "tool args and result count, image has a flat cost",
			messages: []ContextSnapshotMessage{{
				Parts: []MessagePart{
					{Type: PartTypeToolCall, Content: "Read", Args: snapshotStrPtr(`{"path":"a"}`), Result: snapshotStrPtr(`"ok"`)},
					{Type: PartTypeImage},
				},
			}},
			// "Read" (4) + `{"path":"a"}` (12) + `"ok"` (4) = 20 ascii → 20/4 = 5.
			want: 5 + imageEstimateTokens,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := EstimateContextTokens(tc.messages); got != tc.want {
				t.Fatalf("EstimateContextTokens = %d, want %d", got, tc.want)
			}
		})
	}
}

func TestBuildContextSnapshotEstimateMessagesOverride(t *testing.T) {
	snap := BuildContextSnapshot(ContextSnapshotInput{
		TurnMessages: []ContextSnapshotMessage{{
			Parts: []MessagePart{{Type: PartTypeText, Content: "ignored"}},
		}},
		EstimateMessages: []ContextSnapshotMessage{{
			Parts: []MessagePart{{Type: PartTypeText, Content: "1234"}},
		}},
	})
	if snap.Usage.ContextEstimate != 1 || snap.Usage.MessageCount != 1 {
		t.Fatalf("usage = %+v", snap.Usage)
	}
}

func TestDecodeToolArgs(t *testing.T) {
	tests := []struct {
		name string
		part MessagePart
		want map[string]any
	}{
		{name: "nil args", part: MessagePart{}, want: nil},
		{name: "blank args", part: MessagePart{Args: snapshotStrPtr("  ")}, want: nil},
		{name: "invalid json", part: MessagePart{Args: snapshotStrPtr("{oops")}, want: nil},
		{name: "object", part: MessagePart{Args: snapshotStrPtr(`{"path":"a"}`)},
			want: map[string]any{"path": "a"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := DecodeToolArgs(tc.part); !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("DecodeToolArgs = %v, want %v", got, tc.want)
			}
		})
	}
}
