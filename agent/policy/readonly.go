// Package policy provides the default local approval policy used by the
// standalone cortex server (and reusable by other hosts).
//
// It is intentionally conservative: Bash is limited to read-only commands,
// writes are limited to the workspace (or /tmp), and anything that can execute
// arbitrary code or touch credentials is denied. Hosts that need a different
// baseline supply their own rules through the approval broker.
package policy

import (
	"encoding/json"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/xichan96/cortex/pkg/file"
)

// Mode is how the standalone server resolves approval requests.
type Mode string

const (
	// Auto applies the read-only/workspace policy below.
	Auto Mode = "auto"
	// Allow approves every request. Use only in trusted local environments.
	Allow Mode = "allow"
	// Deny rejects every request.
	Deny Mode = "deny"
)

// NormalizeMode maps arbitrary input to a known mode; unknown values become
// Auto (the safe default).
func NormalizeMode(raw string) Mode {
	switch Mode(strings.ToLower(strings.TrimSpace(raw))) {
	case Allow:
		return Allow
	case Deny:
		return Deny
	default:
		return Auto
	}
}

// Decide resolves one approval request. workspace is the server's workspace
// root used for write checks. The reason is shown to the model.
func Decide(mode Mode, tool, arguments, workspace string) (bool, string) {
	switch NormalizeMode(string(mode)) {
	case Allow:
		return true, "auto-approved (allow mode)"
	case Deny:
		return false, "auto-denied (deny mode)"
	}
	switch tool {
	case "Bash", "command", "execute_command":
		return DecideBash(arguments)
	case "Write", "Edit":
		return DecideWrite(arguments, workspace)
	default:
		return false, "no automatic approval policy for tool " + tool
	}
}

// DecideBash allows only read-only shell commands.
//
// It runs the rule engine first (built-in rules, embed in default_rules.yaml)
// and falls back to the legacy read-only gate below when the engine reaches no
// verdict. The legacy gate is kept as the fail-closed floor: a rule engine
// "allow" is still vetoed when the command touches credentials or is not on the
// read-only list.
func DecideBash(arguments string) (bool, string) {
	cmd := extractCommand(arguments)
	if cmd == "" {
		return false, "无法解析命令内容"
	}
	// The rule engine is an extension layer, not a replacement: the legacy
	// read-only gate below stays the authority for what auto mode approves.
	// A rule engine denial (forbidden/prompt) is trusted and short-circuits;
	// an allow verdict changes nothing, because the legacy gate is stricter
	// and knows about the parameter-level read-only checks the YAML rules do
	// not encode (unzip -l, tar -t, timeout, nvidia-smi, ...).
	if ok, reason, decided := decideBashWithRules(cmd); decided && !ok {
		return false, reason
	}
	lower := strings.ToLower(cmd)
	if commandSubstitution(cmd) {
		return false, "命令包含 $()/反引号子命令，可能执行任意代码，已拒绝"
	}
	if hasBackgroundOperator(cmd) {
		return false, "命令包含后台执行（&），只允许同步只读命令"
	}
	for _, re := range forbiddenPatterns {
		if re.MatchString(lower) {
			return false, "命令命中危险模式（" + re.String() + "）"
		}
	}
	for _, p := range sensitivePaths {
		if strings.Contains(lower, p) {
			return false, "命令访问敏感路径（" + p + "），已拒绝"
		}
	}
	if !allSegmentsReadOnly(cmd) {
		return false, "命令含有未列入只读清单的片段；Bash 只允许只读命令，读文件用 Read、写文件用 Write/Edit、搜索用 Glob/Grep"
	}
	return true, "只读命令"
}

// DecideWrite allows writes under workspace or /tmp.
func DecideWrite(arguments, workspace string) (bool, string) {
	var m map[string]interface{}
	if err := json.Unmarshal([]byte(arguments), &m); err != nil {
		return false, "无法解析写文件参数"
	}
	path, _ := m["file_path"].(string)
	if path == "" {
		path, _ = m["path"].(string)
	}
	if path == "" {
		return false, "缺少目标路径"
	}
	root := strings.TrimSpace(workspace)
	if root == "" {
		root = "."
	}
	absRoot, err := filepath.Abs(root)
	if err != nil {
		return false, "无法解析工作区路径"
	}
	absPath := path
	if !filepath.IsAbs(absPath) {
		absPath = filepath.Join(absRoot, absPath)
	}
	absPath, err = filepath.Abs(absPath)
	if err != nil {
		return false, "无法解析目标路径"
	}
	// Resolve symlinks before comparing: a link inside the workspace that
	// points outside it must not authorize the write.
	realRoot, err := file.ResolveExistingPrefix(absRoot)
	if err != nil {
		return false, "无法解析工作区路径"
	}
	realPath, err := file.ResolveExistingPrefix(absPath)
	if err != nil {
		return false, "无法解析目标路径"
	}
	underTmp := false
	if realTmp, err := file.ResolveExistingPrefix("/tmp"); err == nil {
		underTmp = underRoot(realTmp, realPath)
	}
	if underRoot(realRoot, realPath) || underTmp {
		return true, "写入工作区或 /tmp"
	}
	return false, "只能写工作区或 /tmp，收到 " + path
}

func underRoot(root, target string) bool {
	rel, err := filepath.Rel(root, target)
	if err != nil || strings.HasPrefix(rel, "..") || filepath.IsAbs(rel) {
		return false
	}
	return true
}

// ---------- 命令拆分 ----------

func splitCommandSegments(cmd string) []string {
	var out []string
	var b strings.Builder
	var quote byte
	for i := 0; i < len(cmd); i++ {
		ch := cmd[i]
		switch quote {
		case '\'':
			b.WriteByte(ch)
			if ch == '\'' {
				quote = 0
			}
			continue
		case '"':
			if ch == '\\' && i+1 < len(cmd) {
				b.WriteByte(ch)
				i++
				b.WriteByte(cmd[i])
				continue
			}
			b.WriteByte(ch)
			if ch == '"' {
				quote = 0
			}
			continue
		}
		if ch == '\\' && i+1 < len(cmd) {
			b.WriteByte(ch)
			i++
			b.WriteByte(cmd[i])
			continue
		}
		switch ch {
		case '\'', '"':
			quote = ch
			b.WriteByte(ch)
		case ';', '\n':
			out = append(out, b.String())
			b.Reset()
		case '|':
			if i+1 < len(cmd) && cmd[i+1] == '|' {
				i++
			}
			out = append(out, b.String())
			b.Reset()
		case '&':
			if i+1 < len(cmd) && cmd[i+1] == '&' {
				i++
				out = append(out, b.String())
				b.Reset()
				continue
			}
			b.WriteByte(ch)
		default:
			b.WriteByte(ch)
		}
	}
	if strings.TrimSpace(b.String()) != "" {
		out = append(out, b.String())
	}
	return out
}

func commandSubstitution(cmd string) bool {
	var quote byte
	for i := 0; i < len(cmd); i++ {
		ch := cmd[i]
		if quote == '\'' {
			if ch == '\'' {
				quote = 0
			}
			continue
		}
		if ch == '\\' && i+1 < len(cmd) {
			i++
			continue
		}
		if quote == '"' {
			if ch == '"' {
				quote = 0
				continue
			}
			if ch == '`' || (ch == '$' && i+1 < len(cmd) && cmd[i+1] == '(') {
				return true
			}
			continue
		}
		switch ch {
		case '\'', '"':
			quote = ch
		case '`':
			return true
		case '$':
			if i+1 < len(cmd) && cmd[i+1] == '(' {
				return true
			}
		}
	}
	return false
}

func hasBackgroundOperator(cmd string) bool {
	var quote byte
	for i := 0; i < len(cmd); i++ {
		ch := cmd[i]
		if quote == '\'' {
			if ch == '\'' {
				quote = 0
			}
			continue
		}
		if ch == '\\' && i+1 < len(cmd) {
			i++
			continue
		}
		if quote == '"' {
			if ch == '"' {
				quote = 0
			}
			continue
		}
		switch ch {
		case '\'', '"':
			quote = ch
		case '&':
			next, prev := byte(0), byte(0)
			if i+1 < len(cmd) {
				next = cmd[i+1]
			}
			if i > 0 {
				prev = cmd[i-1]
			}
			if next != '&' && next != '>' && prev != '>' && prev != '&' {
				return true
			}
		}
	}
	return false
}

func allSegmentsReadOnly(cmd string) bool {
	segments := splitCommandSegments(cmd)
	if len(segments) == 0 {
		return false
	}
	for _, seg := range segments {
		fields := strings.Fields(strings.TrimSpace(seg))
		if len(fields) == 0 {
			continue
		}
		var ok bool
		if fields, ok = stripRedirections(fields); !ok {
			return false
		}
		if !commandFieldsReadOnly(fields) {
			return false
		}
	}
	return true
}

func stripRedirections(fields []string) ([]string, bool) {
	out := make([]string, 0, len(fields))
	for i := 0; i < len(fields); i++ {
		f := fields[i]
		switch f {
		case "2>&1", "1>&2", ">&2":
			continue
		case ">", ">>", "1>", "1>>", "2>", "2>>", "&>", "&>>", "<":
			if i+1 >= len(fields) || fields[i+1] != "/dev/null" {
				return nil, false
			}
			i++
			continue
		}
		if strings.HasSuffix(f, "/dev/null") {
			if strings.HasPrefix(f, ">") || strings.HasPrefix(f, "1>") ||
				strings.HasPrefix(f, "2>") || strings.HasPrefix(f, "&>") {
				continue
			}
		}
		if strings.ContainsAny(f, "<>") {
			return nil, false
		}
		out = append(out, f)
	}
	return out, true
}

func commandFieldsReadOnly(fields []string) bool {
	if len(fields) == 0 {
		return false
	}
	for strings.Contains(fields[0], "=") && !strings.HasPrefix(fields[0], "-") {
		if len(fields) <= 1 {
			return false
		}
		fields = fields[1:]
	}
	head := fields[0]
	switch head {
	case "pdftotext":
		return pdftotextStdoutOnly(fields)
	case "unzip":
		return unzipReadOnly(fields)
	case "tar":
		return tarReadOnly(fields)
	case "command":
		return commandProbeOnly(fields)
	case "timeout":
		return timeoutReadOnly(fields)
	case "nvidia-smi":
		return nvidiaSMIReadOnly(fields)
	case "date":
		return dateReadOnly(fields)
	case "hostname":
		return hostnameReadOnly(fields)
	case "sort":
		return sortReadOnly(fields)
	case "uniq":
		return uniqReadOnly(fields)
	case "file":
		return fileReadOnly(fields)
	case "rg":
		return rgReadOnly(fields)
	case "ps":
		return psReadOnly(fields)
	}
	_, ok := readOnlyCommands[head]
	return ok
}

// ---------- 参数级校验 ----------

func pdftotextStdoutOnly(fields []string) bool {
	return len(fields) >= 3 && fields[len(fields)-1] == "-"
}

var unzipReadOnlyFlags = map[string]struct{}{"-l": {}, "-p": {}, "-Z1": {}}

func unzipReadOnly(fields []string) bool {
	if len(fields) < 3 {
		return false
	}
	hasFlag, hasOperand := false, false
	for _, f := range fields[1:] {
		if strings.HasPrefix(f, "-") {
			if _, ok := unzipReadOnlyFlags[f]; !ok {
				return false
			}
			hasFlag = true
			continue
		}
		hasOperand = true
	}
	return hasFlag && hasOperand
}

var tarReadOnlyFlags = map[string]struct{}{"-t": {}, "-tf": {}, "-tvf": {}, "-xO": {}, "-xOf": {}}

func tarReadOnly(fields []string) bool {
	if len(fields) < 3 {
		return false
	}
	if _, ok := tarReadOnlyFlags[fields[1]]; !ok {
		return false
	}
	for _, f := range fields[2:] {
		if strings.HasPrefix(f, "-") {
			return false
		}
	}
	return true
}

func commandProbeOnly(fields []string) bool {
	if len(fields) < 3 || (fields[1] != "-v" && fields[1] != "-V") {
		return false
	}
	for _, f := range fields[2:] {
		if strings.HasPrefix(f, "-") {
			return false
		}
	}
	return true
}

func timeoutReadOnly(fields []string) bool {
	if len(fields) < 3 || strings.HasPrefix(fields[1], "-") {
		return false
	}
	for _, f := range fields[1:] {
		if strings.ContainsAny(f, "<>") {
			return false
		}
	}
	return commandFieldsReadOnly(fields[2:])
}

var nvidiaSMIQueryFlags = map[string]struct{}{
	"-q": {}, "--query": {}, "-L": {}, "--list-gpus": {},
	"-i": {}, "--id": {},
	"--query-gpu": {}, "--query-compute-apps": {}, "--query-accounted-apps": {},
	"--format": {}, "--csv": {}, "--noheader": {}, "--nounits": {},
	"-d": {}, "--display": {},
	"--help": {}, "-h": {}, "--version": {},
	"--xml-format": {}, "--loop": {},
}

func nvidiaSMIReadOnly(fields []string) bool {
	for _, f := range fields[1:] {
		if strings.HasPrefix(f, "-") {
			flag := strings.SplitN(f, "=", 2)[0]
			if _, ok := nvidiaSMIQueryFlags[flag]; !ok {
				return false
			}
			continue
		}
		if isDigitsComma(f) || isUpperSection(f) {
			continue
		}
		return false
	}
	return true
}

func isDigitsComma(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if (r < '0' || r > '9') && r != ',' {
			return false
		}
	}
	return true
}

func isUpperSection(s string) bool {
	hasLetter := false
	for _, r := range s {
		switch {
		case r >= 'A' && r <= 'Z':
			hasLetter = true
		case r >= '0' && r <= '9', r == '_', r == ',':
		default:
			return false
		}
	}
	return hasLetter
}

func dateReadOnly(fields []string) bool {
	for _, f := range fields[1:] {
		if strings.HasPrefix(f, "+") {
			continue
		}
		if f == "-s" || strings.HasPrefix(f, "-s") || strings.HasPrefix(f, "--set") {
			return false
		}
		if strings.HasPrefix(f, "-") {
			continue
		}
		if isAllDigits(f) && (len(f) == 8 || len(f) == 10 || len(f) == 12) {
			return false
		}
	}
	return true
}

func isAllDigits(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

func hostnameReadOnly(fields []string) bool {
	query := map[string]struct{}{
		"-f": {}, "--fqdn": {}, "-s": {}, "--short": {},
		"-d": {}, "--domain": {}, "-i": {}, "--ip-address": {},
		"-I": {}, "--all-ip-addresses": {}, "-a": {}, "--alias": {}, "-A": {},
	}
	for _, f := range fields[1:] {
		if _, ok := query[f]; !ok {
			return false
		}
	}
	return true
}

func sortReadOnly(fields []string) bool {
	for _, f := range fields[1:] {
		if strings.HasPrefix(f, "--") {
			switch strings.SplitN(f, "=", 2)[0] {
			case "--output", "--compress-program", "--temporary-directory":
				return false
			}
			continue
		}
		if strings.HasPrefix(f, "-") && f != "-" && strings.ContainsAny(f[1:], "oT") {
			return false
		}
	}
	return true
}

func uniqReadOnly(fields []string) bool {
	operands := 0
	skipNext := false
	for _, f := range fields[1:] {
		if skipNext {
			skipNext = false
			continue
		}
		switch f {
		case "-f", "--skip-fields", "-s", "--skip-chars", "-w", "--check-chars":
			skipNext = true
			continue
		}
		if strings.HasPrefix(f, "--") {
			continue
		}
		if strings.HasPrefix(f, "-") && f != "-" {
			continue
		}
		operands++
	}
	return operands <= 1
}

func fileReadOnly(fields []string) bool {
	for _, f := range fields[1:] {
		flag := strings.SplitN(f, "=", 2)[0]
		if flag == "-C" || flag == "--compile" {
			return false
		}
	}
	return true
}

func rgReadOnly(fields []string) bool {
	for _, f := range fields[1:] {
		switch strings.SplitN(f, "=", 2)[0] {
		case "--pre", "--hostname-bin":
			return false
		}
	}
	return true
}

func psReadOnly(fields []string) bool {
	for _, f := range fields[1:] {
		if f == "e" || f == "E" || f == "-E" {
			return false
		}
		if strings.HasPrefix(f, "-") {
			continue
		}
		switch f {
		case "aux", "ax", "a", "x", "u", "auxf", "auxww", "ef", "efww":
			continue
		}
		if strings.ContainsAny(f, "eE") {
			return false
		}
	}
	return true
}

// ---------- 清单 ----------

var readOnlyCommands = map[string]struct{}{
	"ls": {}, "cat": {}, "head": {}, "tail": {},
	"grep": {}, "egrep": {}, "rg": {}, "wc": {},
	"sort": {}, "uniq": {}, "cut": {}, "tr": {},
	"echo": {}, "pwd": {}, "date": {}, "whoami": {}, "hostname": {}, "uname": {},
	"jq": {}, "diff": {}, "stat": {}, "file": {}, "pdfinfo": {},
	"du": {}, "df": {}, "free": {}, "uptime": {}, "ps": {}, "id": {},
	"which": {}, "test": {}, "true": {}, "false": {},
	"nvidia-smi": {}, "lspci": {},
}

var sensitivePaths = []string{
	"/etc/shadow", "/etc/passwd", "/etc/ssh/",
	".ssh", "id_rsa", "id_ed25519", ".aws", ".kube", ".netrc",
	".npmrc", ".pypirc", ".git-credentials", ".dojo-api-token",
	".docker/config.json", ".config/gcloud",
	".env", "credentials", "docker.sock", "/environ",
}

var forbiddenPatterns = []*regexp.Regexp{
	regexp.MustCompile(`\brm\s+(-[a-zA-Z]*[rf][a-zA-Z]*\s+)*/(\s|$)`),
	regexp.MustCompile(`\brm\s+-[a-zA-Z]*[rf]`),
	regexp.MustCompile(`\bgit\s+push\b`),
	regexp.MustCompile(`\b(git|docker)\s+.*\b--force\b`),
	regexp.MustCompile(`\bmkfs\b|\bdd\s+.*\bof=/dev/`),
	regexp.MustCompile(`>\s*/etc/|>\s*/root/`),
	regexp.MustCompile(`\b(shutdown|reboot|halt|poweroff)\b`),
	regexp.MustCompile(`\bkill(all)?\s+-9\s+1\b`),
	regexp.MustCompile(`\bchmod\s+777\s+/`),
	regexp.MustCompile(`\bcurl\b.*\|\s*(sh|bash)\b`),
	regexp.MustCompile(`\bwget\b.*\|\s*(sh|bash)\b`),
	regexp.MustCompile(`\bsudo\b`),
}

func extractCommand(arguments string) string {
	var m map[string]interface{}
	if err := json.Unmarshal([]byte(arguments), &m); err != nil {
		return strings.TrimSpace(strings.Trim(arguments, `"`))
	}
	for _, key := range []string{"command", "cmd", "script"} {
		if v, ok := m[key].(string); ok {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

// defaultEngine is the shared rule evaluator built from the embedded rules.
// It is immutable after construction and safe for concurrent use.
var defaultEngine = NewEngine(DefaultRules())

// decideBashWithRules evaluates cmd against the built-in rule set. It reports
// decided=false when the engine has no opinion (no rule matched and nothing
// escalated), so the caller can fall back to the legacy gate.
//
// A rule engine verdict is only trusted for denial: an "allow" verdict still
// goes through the legacy read-only gate, which is the stricter of the two.
func decideBashWithRules(cmd string) (allowed bool, reason string, decided bool) {
	res := defaultEngine.Evaluate(cmd, EvalOptions{})
	if res.Decision >= DecisionPrompt {
		// A parse failure means the engine never saw a command, not that it
		// judged one dangerous; the legacy gate below parses the same string
		// with its own scanner and stays the authority for malformed input.
		if !res.Escalated && len(res.Matched) == 0 {
			return true, "", false
		}
		return false, "命令被规则引擎拒绝：" + res.Summary(), true
	}
	// allow / no verdict: leave the decision to the legacy gate.
	return true, "", false
}
