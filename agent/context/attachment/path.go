package attachment

import (
	"bytes"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"github.com/xichan96/cortex/agent/workspace"
)

// Default read limits. The probe is deliberately short: PDFs, images and
// archives almost always contain a NUL or invalid UTF-8 in the first 8 KiB, so
// reading a whole large file to classify it is wasted work. Text is capped at
// 64 KiB before rune truncation so a huge log never enters memory in full.
const (
	DefaultMaxDirEntries = 40
	DefaultMaxProbeBytes = 8 << 10
	DefaultMaxReadBytes  = 64 << 10
	DefaultMaxFileRunes  = 4000
)

// ReadOptions tunes ReadPathWith. The zero value uses the defaults above and
// host-neutral wording; hosts that localize the prompt supply DirPrefix and
// BinaryNote.
type ReadOptions struct {
	MaxDirEntries int
	MaxProbeBytes int
	MaxReadBytes  int
	MaxFileRunes  int
	// DirPrefix precedes a directory listing. Defaults to "（directory）\n".
	DirPrefix string
	// BinaryNote renders the placeholder for a binary file. Defaults to a
	// neutral English note when nil.
	BinaryNote func(ref string) string
}

func (o ReadOptions) withDefaults() ReadOptions {
	if o.MaxDirEntries <= 0 {
		o.MaxDirEntries = DefaultMaxDirEntries
	}
	if o.MaxProbeBytes <= 0 {
		o.MaxProbeBytes = DefaultMaxProbeBytes
	}
	if o.MaxReadBytes <= 0 {
		o.MaxReadBytes = DefaultMaxReadBytes
	}
	if o.MaxFileRunes <= 0 {
		o.MaxFileRunes = DefaultMaxFileRunes
	}
	if o.DirPrefix == "" {
		o.DirPrefix = "（directory）\n"
	}
	if o.BinaryNote == nil {
		o.BinaryNote = func(ref string) string {
			return "（binary file, not inlined; read it with a tool if needed: " + ref + "）"
		}
	}
	return o
}

// ResolvePathInRoot interprets ref as an absolute path inside root.
//
// A relative ref is joined under root; an absolute ref must already be inside
// it. A `..` that still points outside after Clean is rejected.
func ResolvePathInRoot(root, ref string) (string, bool) {
	root = filepath.Clean(strings.TrimSpace(root))
	ref = strings.TrimSpace(filepath.FromSlash(ref))
	if root == "" || root == "." || ref == "" || HasControlRunes(ref) {
		return "", false
	}
	if strings.ContainsAny(ref, "*?[{}]") {
		return "", false
	}

	var candidate string
	if filepath.IsAbs(ref) {
		candidate = filepath.Clean(ref)
	} else {
		cleaned := filepath.Clean(ref)
		if cleaned == "." || cleaned == ".." ||
			strings.HasPrefix(cleaned, ".."+string(filepath.Separator)) {
			return "", false
		}
		candidate = filepath.Join(root, cleaned)
	}
	candidate = filepath.Clean(candidate)

	rel, err := filepath.Rel(root, candidate)
	if err != nil || rel == "." || rel == ".." ||
		strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", false
	}
	return candidate, true
}

// ResolvePathInRoots resolves ref against the first root that accepts it,
// preserving the caller's root order (session workspace first, shared root
// second, typically).
func ResolvePathInRoots(roots []string, ref string) (string, bool) {
	for _, root := range roots {
		if root = strings.TrimSpace(root); root == "" {
			continue
		}
		if full, ok := ResolvePathInRoot(root, ref); ok {
			return full, true
		}
	}
	return "", false
}

// PathWithin reports whether target is root or inside it. Inputs are cleaned,
// not symlink-resolved; callers that accept symlinks must EvalSymlinks first.
func PathWithin(root, target string) bool {
	rel, err := filepath.Rel(filepath.Clean(root), filepath.Clean(target))
	if err != nil {
		return false
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// PathAllowedInRoots is the default file-attachment boundary: the resolved,
// symlink-free path must be a regular file or directory inside one of roots.
// Hosts that also require the path to have been observed in the conversation
// pass their own PathAllowed callback instead.
func PathAllowedInRoots(roots []string, ref string) bool {
	for _, root := range roots {
		root = strings.TrimSpace(root)
		if root == "" {
			continue
		}
		candidate, ok := ResolvePathInRoot(root, ref)
		if !ok {
			continue
		}
		info, err := os.Stat(candidate)
		if err != nil {
			continue
		}
		resolvedRoot, err := filepath.EvalSymlinks(filepath.Clean(root))
		if err != nil {
			continue
		}
		resolved, err := filepath.EvalSymlinks(candidate)
		if err != nil || !PathWithin(resolvedRoot, resolved) {
			continue
		}
		if info.IsDir() || info.Mode().IsRegular() {
			return true
		}
	}
	return false
}

// ReadPath reads an attachment for prompt injection, trying each root in
// order. It returns "" when nothing can be read; callers render the fallback
// note.
func ReadPath(roots []string, ref string) string {
	return ReadPathWith(ReadOptions{}, roots, ref)
}

// ReadPathWith is ReadPath with explicit limits and wording.
func ReadPathWith(opts ReadOptions, roots []string, ref string) string {
	opts = opts.withDefaults()
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return ""
	}
	for _, root := range roots {
		root = strings.TrimSpace(root)
		if root == "" {
			continue
		}
		full, ok := ResolvePathInRoot(root, ref)
		if !ok {
			continue
		}
		// A symlink may point outside the root: resolve first, then re-check
		// containment against the resolved root.
		resolvedRoot, err := filepath.EvalSymlinks(filepath.Clean(root))
		if err != nil {
			continue
		}
		resolved, err := filepath.EvalSymlinks(full)
		if err != nil {
			continue
		}
		if !PathWithin(resolvedRoot, resolved) {
			continue
		}
		info, err := os.Stat(resolved)
		if err != nil {
			continue
		}
		if info.IsDir() {
			entries, err := os.ReadDir(resolved)
			if err != nil {
				continue
			}
			var names []string
			for _, entry := range entries {
				if len(names) >= opts.MaxDirEntries {
					break
				}
				names = append(names, entry.Name())
			}
			if len(names) == 0 {
				return ""
			}
			return opts.DirPrefix + strings.Join(names, "\n")
		}
		if content, ok := readFile(opts, resolved, ref); ok {
			return content
		}
	}
	return ""
}

// readFile reads one regular file for inline injection.
//
// Only the first probe window is classified: a NUL or invalid UTF-8 means
// binary, which is represented by a one-line path hint instead of mojibake.
// Text is read up to MaxReadBytes and then truncated by runes. The second
// return value reports success; false lets the caller try the next root.
func readFile(opts ReadOptions, full, ref string) (string, bool) {
	file, err := os.Open(full)
	if err != nil {
		return "", false
	}
	defer file.Close()

	probe := make([]byte, opts.MaxProbeBytes)
	n, err := io.ReadFull(file, probe)
	if err != nil && !errors.Is(err, io.ErrUnexpectedEOF) && !errors.Is(err, io.EOF) {
		return "", false
	}
	probe = probe[:n]
	if ProbeLooksBinary(probe) {
		return opts.BinaryNote(ref), true
	}

	// Re-read text from the start, with a few extra bytes so the byte cap
	// always lands on a complete multi-byte character.
	if _, err := file.Seek(0, io.SeekStart); err != nil {
		return "", false
	}
	buf := make([]byte, opts.MaxReadBytes+utf8.UTFMax)
	read, err := io.ReadFull(file, buf)
	if err != nil && !errors.Is(err, io.ErrUnexpectedEOF) && !errors.Is(err, io.EOF) {
		return "", false
	}
	buf = buf[:read]
	content := workspace.TrimContent(buf, int64(opts.MaxReadBytes))
	// The text window may still contain NUL/invalid UTF-8 (for example a
	// binary file with a .txt extension): degrade to the path hint.
	if bytes.IndexByte(content, 0) >= 0 || !utf8.Valid(content) {
		return opts.BinaryNote(ref), true
	}
	return TruncateRunes(string(content), opts.MaxFileRunes), true
}

// ProbeLooksBinary reports whether the probe window looks binary: it contains
// a NUL, or an invalid UTF-8 sequence that is complete (not merely a
// multi-byte character cut in half by the window boundary).
func ProbeLooksBinary(probe []byte) bool {
	if bytes.IndexByte(probe, 0) >= 0 {
		return true
	}
	for i := 0; i < len(probe); {
		r, size := utf8.DecodeRune(probe[i:])
		if r == utf8.RuneError && size == 1 {
			return utf8.FullRune(probe[i:])
		}
		i += size
	}
	return false
}
