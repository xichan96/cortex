package approval

import "testing"

func TestPolicySenderManualAndAnswer(t *testing.T) {
	s := NewPolicySender("manual")
	var got []bool
	s.SetReply(func(_ string, approved bool, _ string) { got = append(got, approved) })

	s.SendToolApprovalRequest("s1", "r1", "Bash", `{"command":"rm -rf /"}`)
	if s.Pending() != 1 {
		t.Fatalf("pending = %d, want 1", s.Pending())
	}
	if len(got) != 0 {
		t.Fatal("manual mode must not answer automatically")
	}
	if !s.Answer("r1", false) {
		t.Fatal("answer should find the request")
	}
	if len(got) != 1 || got[0] {
		t.Fatalf("answers = %v", got)
	}
	if s.Pending() != 0 {
		t.Fatalf("pending after answer = %d", s.Pending())
	}
	if s.Answer("missing", true) {
		t.Fatal("unknown request must not be answered")
	}
}

func TestPolicySenderAutoDecision(t *testing.T) {
	s := NewPolicySender("auto")
	s.SetWorkspaceRoot("/work")
	var got []string
	s.SetReply(func(_ string, approved bool, reason string) {
		state := "deny"
		if approved {
			state = "allow"
		}
		got = append(got, state+":"+reason)
	})
	s.SetDecider(func(tool, arguments, workspace string) (bool, string) {
		if workspace != "/work" {
			t.Fatalf("workspace = %q", workspace)
		}
		return tool == "Read", "policy"
	})

	s.SendToolApprovalRequest("s1", "allow", "Read", "{}")
	s.SendToolApprovalRequest("s1", "deny", "Bash", "{}")
	if len(got) != 2 || got[0] != "allow:policy" || got[1] != "deny:policy" {
		t.Fatalf("answers = %v", got)
	}
}

func TestPolicySenderAutoSessionOverride(t *testing.T) {
	s := NewPolicySender("manual")
	s.SetAutoSession(func(sessionID string) bool { return sessionID == "task" })
	s.SetDecider(func(string, string, string) (bool, string) { return true, "task policy" })
	var answered bool
	s.SetReply(func(_ string, approved bool, _ string) { answered = approved })

	s.SendToolApprovalRequest("task", "r1", "Read", "{}")
	if !answered || s.Pending() != 0 {
		t.Fatalf("unattended request not auto-decided: pending=%d answered=%v", s.Pending(), answered)
	}
}

func TestPolicySenderRemoteWriteFailsClosed(t *testing.T) {
	s := NewPolicySender("auto")
	s.SetRemoteWrite(func(sessionID string) bool { return sessionID == "remote" })
	s.SetDecider(func(tool, _, _ string) (bool, string) { return true, "looks local" })
	var decisions []bool
	s.SetReply(func(_ string, approved bool, _ string) { decisions = append(decisions, approved) })

	s.SendToolApprovalRequest("local", "l1", "Write", `{"path":"/work/a.txt"}`)
	s.SendToolApprovalRequest("remote", "r1", "Write", `{"path":"/work/a.txt"}`)
	if len(decisions) != 2 || !decisions[0] || decisions[1] {
		t.Fatalf("decisions = %v", decisions)
	}
}
