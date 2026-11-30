package workspace

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"time"
	"unicode/utf8"
)

// List returns one directory level. Internal directories and symlinks that
// escape the workspace are never visible.
func (s *Service) List(ctx context.Context, userID, convID, rawPath, q string) (*Entries, error) {
	if err := s.authorize(ctx, userID, convID); err != nil {
		return nil, err
	}
	target, err := s.resolveTarget(rawPath)
	if err != nil {
		return nil, err
	}
	if !target.info.IsDir() {
		return nil, ErrInvalid
	}
	var parent *string
	if target.rel != "" {
		p := path.Dir(target.rel)
		if p == "." {
			p = ""
		}
		parent = &p
	}
	dirEntries, err := os.ReadDir(target.full)
	if err != nil {
		return nil, ErrUnavailable
	}
	filter := strings.ToLower(strings.TrimSpace(q))
	entries := make([]Entry, 0, len(dirEntries))
	for _, dirEntry := range dirEntries {
		name := dirEntry.Name()
		if name == InternalDir || name == TrashDir {
			continue
		}
		if filter != "" && !strings.Contains(strings.ToLower(name), filter) {
			continue
		}
		rel := name
		if target.rel != "" {
			rel = target.rel + "/" + name
		}
		joined := filepath.Join(target.full, name)
		full := joined
		if dirEntry.Type()&os.ModeSymlink != 0 {
			resolved, err := filepath.EvalSymlinks(full)
			if err != nil || !within(target.root, resolved) {
				continue
			}
			if hidden, err := filepath.Rel(target.root, resolved); err == nil &&
				pathHidden(filepath.ToSlash(hidden)) {
				continue
			}
			full = resolved
		}
		info, err := os.Stat(full)
		if err != nil {
			continue
		}
		entries = append(entries, entryOf(rel, name, info))
	}
	sort.Slice(entries, func(i, j int) bool {
		dirI, dirJ := entries[i].Kind == "dir", entries[j].Kind == "dir"
		if dirI != dirJ {
			return dirI
		}
		nameI, nameJ := strings.ToLower(entries[i].Name), strings.ToLower(entries[j].Name)
		if nameI != nameJ {
			return nameI < nameJ
		}
		return entries[i].Name < entries[j].Name
	})
	if len(entries) > s.opts.ListLimit {
		entries = entries[:s.opts.ListLimit]
	}
	return &Entries{Path: target.rel, Parent: parent, Entries: entries}, nil
}

// Read returns a text preview. Binary files and files over ReadLimit set flags
// instead of failing.
func (s *Service) Read(ctx context.Context, userID, convID, rawPath string) (*File, error) {
	if err := s.authorize(ctx, userID, convID); err != nil {
		return nil, err
	}
	target, err := s.resolveTarget(rawPath)
	if err != nil {
		return nil, err
	}
	if !target.info.Mode().IsRegular() {
		return nil, ErrInvalid
	}
	file, err := os.Open(target.full)
	if err != nil {
		return nil, ErrUnavailable
	}
	defer file.Close()

	buf := make([]byte, s.opts.ReadLimit+utf8.UTFMax)
	read, err := io.ReadFull(file, buf)
	if err != nil && !errors.Is(err, io.ErrUnexpectedEOF) && !errors.Is(err, io.EOF) {
		return nil, ErrUnavailable
	}
	buf = buf[:read]
	truncated := target.info.Size() > s.opts.ReadLimit
	content := TrimContent(buf, s.opts.ReadLimit)
	result := &File{
		Path: target.rel, Name: path.Base(target.rel),
		Size: target.info.Size(), Mtime: target.info.ModTime().UnixMilli(),
		Truncated: truncated,
	}
	if bytes.IndexByte(content, 0) >= 0 || !utf8.Valid(content) {
		result.Binary = true
	} else {
		result.Content = string(content)
	}
	return result, nil
}

// OpenDownload opens a regular file for streaming. The caller closes it.
func (s *Service) OpenDownload(ctx context.Context, userID, convID, rawPath string) (io.ReadCloser, string, int64, error) {
	if err := s.authorize(ctx, userID, convID); err != nil {
		return nil, "", 0, err
	}
	target, err := s.resolveTarget(rawPath)
	if err != nil {
		return nil, "", 0, err
	}
	if !target.info.Mode().IsRegular() || target.info.Size() > s.opts.DownloadLimit {
		return nil, "", 0, ErrInvalid
	}
	file, err := os.Open(target.full)
	if err != nil {
		return nil, "", 0, ErrUnavailable
	}
	return file, path.Base(target.rel), target.info.Size(), nil
}

// Save writes text to an existing regular text file using base_mtime as an
// optimistic lock.
func (s *Service) Save(ctx context.Context, userID, convID, rawPath, content string, baseMtime int64) (*Saved, error) {
	if err := s.authorize(ctx, userID, convID); err != nil {
		return nil, err
	}
	if int64(len(content)) > s.opts.SaveLimit {
		return nil, ErrInvalid
	}
	target, err := s.resolveTarget(rawPath)
	if err != nil {
		return nil, err
	}
	if !target.info.Mode().IsRegular() || target.info.Size() > s.opts.SaveLimit {
		return nil, ErrInvalid
	}
	existing, err := os.ReadFile(target.full)
	if err != nil {
		return nil, ErrUnavailable
	}
	if bytes.IndexByte(existing, 0) >= 0 || !utf8.Valid(existing) {
		return nil, ErrInvalid
	}
	if target.info.ModTime().UnixMilli() != baseMtime {
		return nil, ErrConflict
	}
	if err := os.WriteFile(target.full, []byte(content), 0o644); err != nil {
		return nil, ErrUnavailable
	}
	info, err := os.Stat(target.full)
	if err != nil {
		return nil, ErrUnavailable
	}
	return &Saved{Size: info.Size(), Mtime: info.ModTime().UnixMilli()}, nil
}

// Mkdir creates one directory; the parent must exist.
func (s *Service) Mkdir(ctx context.Context, userID, convID, rawPath string) (*Entry, error) {
	if err := s.authorize(ctx, userID, convID); err != nil {
		return nil, err
	}
	parent, name, err := s.resolveCreateTarget(rawPath)
	if err != nil {
		return nil, err
	}
	full := filepath.Join(parent.full, name)
	if _, err := os.Lstat(full); err == nil {
		return nil, ErrInvalid
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, ErrUnavailable
	}
	if err := os.Mkdir(full, 0o755); err != nil {
		return nil, ErrUnavailable
	}
	info, err := os.Stat(full)
	if err != nil {
		return nil, ErrUnavailable
	}
	rel := name
	if parent.rel != "" {
		rel = parent.rel + "/" + name
	}
	entry := entryOf(rel, name, info)
	return &entry, nil
}

// Rename renames within the same directory.
func (s *Service) Rename(ctx context.Context, userID, convID, rawPath, name string) (*Entry, error) {
	if err := s.authorize(ctx, userID, convID); err != nil {
		return nil, err
	}
	name = strings.TrimSpace(name)
	if !validName(name) {
		return nil, ErrInvalid
	}
	source, err := s.resolveTarget(rawPath)
	if err != nil {
		return nil, err
	}
	if source.rel == "" {
		return nil, ErrInvalid
	}
	targetFull := filepath.Join(filepath.Dir(source.full), name)
	if !within(source.root, targetFull) {
		return nil, ErrInvalid
	}
	if _, err := os.Lstat(targetFull); err == nil {
		return nil, ErrInvalid
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, ErrUnavailable
	}
	if err := os.Rename(source.full, targetFull); err != nil {
		return nil, ErrUnavailable
	}
	info, err := os.Stat(targetFull)
	if err != nil {
		return nil, ErrUnavailable
	}
	rel := name
	if dir := path.Dir(source.rel); dir != "." {
		rel = dir + "/" + name
	}
	entry := entryOf(rel, name, info)
	return &entry, nil
}

// Move moves a file or directory into another existing directory.
func (s *Service) Move(ctx context.Context, userID, convID, rawPath, rawDestDir string) (*Entry, error) {
	if err := s.authorize(ctx, userID, convID); err != nil {
		return nil, err
	}
	source, err := s.resolveTarget(rawPath)
	if err != nil {
		return nil, err
	}
	if source.rel == "" {
		return nil, ErrInvalid
	}
	dest, err := s.resolveTarget(rawDestDir)
	if err != nil {
		return nil, err
	}
	if !dest.info.IsDir() {
		return nil, ErrInvalid
	}
	if within(source.full, dest.full) {
		return nil, ErrInvalid
	}
	name := path.Base(source.rel)
	targetFull := filepath.Join(dest.full, name)
	if !within(source.root, targetFull) {
		return nil, ErrInvalid
	}
	if _, err := os.Lstat(targetFull); err == nil {
		return nil, ErrInvalid
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, ErrUnavailable
	}
	if err := os.Rename(source.full, targetFull); err != nil {
		return nil, ErrUnavailable
	}
	info, err := os.Stat(targetFull)
	if err != nil {
		return nil, ErrUnavailable
	}
	rel := name
	if dest.rel != "" {
		rel = dest.rel + "/" + name
	}
	entry := entryOf(rel, name, info)
	return &entry, nil
}

// Delete moves a file or directory into <root>/.trash.
func (s *Service) Delete(ctx context.Context, userID, convID, rawPath string) (*Trashed, error) {
	if err := s.authorize(ctx, userID, convID); err != nil {
		return nil, err
	}
	source, err := s.resolveTarget(rawPath)
	if err != nil {
		return nil, err
	}
	if source.rel == "" {
		return nil, ErrInvalid
	}
	trashDir := filepath.Join(source.root, TrashDir)
	if err := os.MkdirAll(trashDir, 0o755); err != nil {
		return nil, ErrUnavailable
	}
	base := SafeSegment(filepath.Base(source.rel))
	stamp := time.Now().UnixNano()
	trashName := fmt.Sprintf("%d-%s", stamp, base)
	for i := 1; ; i++ {
		if _, err := os.Lstat(filepath.Join(trashDir, trashName)); errors.Is(err, os.ErrNotExist) {
			break
		} else if err != nil {
			return nil, ErrUnavailable
		}
		if i > 100 {
			return nil, ErrUnavailable
		}
		trashName = fmt.Sprintf("%d-%d-%s", stamp, i, base)
	}
	if err := os.Rename(source.full, filepath.Join(trashDir, trashName)); err != nil {
		return nil, ErrUnavailable
	}
	return &Trashed{Path: source.rel, TrashPath: TrashDir + "/" + trashName}, nil
}

// ListDirs lists only directories, for a workspace picker. The uploads root is
// hidden at the top level because it is an implementation detail of the input
// attachment flow.
func (s *Service) ListDirs(ctx context.Context, userID, convID, rawPath string) (*Entries, error) {
	if err := s.authorize(ctx, userID, convID); err != nil {
		return nil, err
	}
	target, err := s.resolveTarget(rawPath)
	if err != nil {
		return nil, err
	}
	if !target.info.IsDir() {
		return nil, ErrInvalid
	}
	var parent *string
	if target.rel != "" {
		p := path.Dir(target.rel)
		if p == "." {
			p = ""
		}
		parent = &p
	}
	dirEntries, err := os.ReadDir(target.full)
	if err != nil {
		return nil, ErrUnavailable
	}
	entries := make([]Entry, 0, len(dirEntries))
	for _, dirEntry := range dirEntries {
		if !dirEntry.IsDir() {
			continue
		}
		name := dirEntry.Name()
		if name == InternalDir || name == TrashDir {
			continue
		}
		if target.rel == "" && name == UploadsDir {
			continue
		}
		rel := name
		if target.rel != "" {
			rel = target.rel + "/" + name
		}
		entries = append(entries, Entry{Name: name, Path: rel, Kind: "dir"})
	}
	sort.Slice(entries, func(i, j int) bool {
		return strings.ToLower(entries[i].Name) < strings.ToLower(entries[j].Name)
	})
	if len(entries) > s.opts.ListLimit {
		entries = entries[:s.opts.ListLimit]
	}
	return &Entries{Path: target.rel, Parent: parent, Entries: entries}, nil
}
