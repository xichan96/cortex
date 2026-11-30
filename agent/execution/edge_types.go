package execution

// Edge protocol payloads. They live here (rather than in a product DTO
// package) so the execution plane is self-contained; hosts may alias them.

type EdgeAgentDevice struct {
	ID           string            `json:"id"`
	ClientID     string            `json:"client_id"`
	Name         string            `json:"name"`
	Hostname     string            `json:"hostname"`
	OS           string            `json:"os"`
	Arch         string            `json:"arch"`
	OSUser       string            `json:"os_user"`
	Version      string            `json:"version"`
	Kind         string            `json:"kind"`
	Labels       map[string]string `json:"labels"`
	Enabled      bool              `json:"enabled"`
	Online       bool              `json:"online"`
	Capabilities []string          `json:"capabilities"`
	LastSeen     int64             `json:"last_seen"`
	LastPeer     string            `json:"last_peer"`
	CreatedAt    int64             `json:"created_at"`
}

type EdgeExecRequest struct {
	DeviceID       string `json:"device_id"`
	UserID         string `json:"user_id"`
	SessionID      string `json:"session_id"`
	Command        string `json:"command"`
	Cwd            string `json:"cwd"`
	TimeoutMS      int    `json:"timeout_ms"`
	MaxOutputBytes int    `json:"max_output_bytes"`
}

type EdgeExecResult struct {
	OK         bool   `json:"ok"`
	Device     string `json:"device"`
	Cwd        string `json:"cwd"`
	ExitCode   int    `json:"exit_code"`
	DurationMS int64  `json:"duration_ms"`
	Stdout     string `json:"stdout"`
	Stderr     string `json:"stderr"`
	Truncated  bool   `json:"truncated"`
	RunID      string `json:"run_id,omitempty"`
}

type EdgeFSReadRequest struct {
	DeviceID  string `json:"device_id"`
	UserID    string `json:"user_id"`
	SessionID string `json:"session_id"`
	Path      string `json:"path"`
	Offset    int64  `json:"offset"`
	Limit     int64  `json:"limit"`
}

type EdgeFSReadResult struct {
	OK        bool   `json:"ok"`
	Device    string `json:"device"`
	Path      string `json:"path"`
	Content   string `json:"content"`
	Size      int64  `json:"size"`
	Offset    int64  `json:"offset"`
	ReadBytes int64  `json:"read_bytes"`
	EOF       bool   `json:"eof"`
	Truncated bool   `json:"truncated"`
	Binary    bool   `json:"binary"`
	RunID     string `json:"run_id,omitempty"`
}

type EdgeFSWriteRequest struct {
	DeviceID  string `json:"device_id"`
	UserID    string `json:"user_id"`
	SessionID string `json:"session_id"`
	Path      string `json:"path"`
	Content   string `json:"content"`
	BaseMtime int64  `json:"base_mtime"`
	Mkdirs    bool   `json:"mkdirs"`
}

type EdgeFSWriteResult struct {
	OK      bool   `json:"ok"`
	Device  string `json:"device"`
	Path    string `json:"path"`
	Size    int64  `json:"size"`
	Mtime   int64  `json:"mtime"`
	Created bool   `json:"created"`
	RunID   string `json:"run_id,omitempty"`
}

type EdgeFSListRequest struct {
	DeviceID  string `json:"device_id"`
	UserID    string `json:"user_id"`
	SessionID string `json:"session_id"`
	Path      string `json:"path"`
}

type EdgeFSEntry struct {
	Name    string `json:"name"`
	Path    string `json:"path"`
	Dir     bool   `json:"dir"`
	Size    int64  `json:"size"`
	Mtime   int64  `json:"mtime"`
	Symlink bool   `json:"symlink"`
}

type EdgeFSListResult struct {
	OK        bool          `json:"ok"`
	Device    string        `json:"device"`
	Path      string        `json:"path"`
	Entries   []EdgeFSEntry `json:"entries"`
	Truncated bool          `json:"truncated"`
	RunID     string        `json:"run_id,omitempty"`
}

type EdgeFSStatRequest struct {
	DeviceID  string `json:"device_id"`
	UserID    string `json:"user_id"`
	SessionID string `json:"session_id"`
	Path      string `json:"path"`
}

type EdgeFSStatResult struct {
	OK      bool   `json:"ok"`
	Device  string `json:"device"`
	Path    string `json:"path"`
	Size    int64  `json:"size"`
	Mtime   int64  `json:"mtime"`
	Mode    uint32 `json:"mode"`
	Dir     bool   `json:"dir"`
	Symlink bool   `json:"symlink"`
	Target  string `json:"target,omitempty"`
	RunID   string `json:"run_id,omitempty"`
}
