package workspace

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"
)

// MaxUploadNameRunes caps the visible file name while keeping the extension.
const MaxUploadNameRunes = 120

// SafeSegment makes an arbitrary id safe as one path segment.
func SafeSegment(value string) string {
	value = filepath.Base(strings.TrimSpace(value))
	value = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f || strings.ContainsRune(`<>:"/\|?*`, r) {
			return '_'
		}
		return r
	}, value)
	value = strings.Trim(value, ". ")
	if value == "" || value == "." || value == ".." {
		return "unknown"
	}
	return value
}

func sanitizeName(name string) string {
	name = SafeSegment(name)
	runes := []rune(name)
	if len(runes) <= MaxUploadNameRunes {
		return name
	}
	ext := filepath.Ext(name)
	extRunes := []rune(ext)
	keep := MaxUploadNameRunes - len(extRunes)
	if keep < 1 {
		return string(runes[:MaxUploadNameRunes])
	}
	return string(runes[:keep]) + ext
}

func uniqueName(dir, name string) (string, error) {
	var buf [6]byte
	if _, err := rand.Read(buf[:]); err != nil {
		return "", err
	}
	candidate := fmt.Sprintf("%s-%s", hex.EncodeToString(buf[:]), name)
	if _, err := os.Stat(filepath.Join(dir, candidate)); errors.Is(err, os.ErrNotExist) {
		return candidate, nil
	}
	candidate = fmt.Sprintf("%d-%s", time.Now().UnixNano(), name)
	if _, err := os.Stat(filepath.Join(dir, candidate)); errors.Is(err, os.ErrNotExist) {
		return candidate, nil
	}
	return "", ErrUnavailable
}

// Upload stores a file into dir (relative to the workspace root). An empty dir
// means uploads/<conversation>, which is created on demand.
func (s *Service) Upload(ctx context.Context, userID, convID, dir, filename string, size int64, r io.Reader) (*Uploaded, error) {
	if err := s.authorize(ctx, userID, convID); err != nil {
		return nil, err
	}
	if size > s.opts.UploadLimit {
		return nil, ErrTooLarge
	}
	_, resolvedRoot, err := s.roots()
	if err != nil {
		return nil, err
	}
	targetRel := ""
	if strings.TrimSpace(dir) == "" {
		targetRel = UploadsDirFor(convID)
		convDir := filepath.Join(resolvedRoot, filepath.FromSlash(targetRel))
		if err := os.MkdirAll(convDir, 0o755); err != nil {
			return nil, ErrUnavailable
		}
	} else {
		targetRel = normalizePath(dir)
	}
	target, err := s.resolveTarget(targetRel)
	if err != nil {
		return nil, err
	}
	if !target.info.IsDir() {
		return nil, ErrInvalid
	}

	safeName := sanitizeName(filename)
	stored, err := uniqueName(target.full, safeName)
	if err != nil {
		return nil, err
	}
	full := filepath.Join(target.full, stored)
	file, err := os.OpenFile(full, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
	if err != nil {
		return nil, ErrUnavailable
	}
	written, copyErr := io.Copy(file, io.LimitReader(r, s.opts.UploadLimit+1))
	closeErr := file.Close()
	if copyErr != nil || closeErr != nil || written > s.opts.UploadLimit {
		_ = os.Remove(full)
		if written > s.opts.UploadLimit {
			return nil, ErrTooLarge
		}
		return nil, ErrUnavailable
	}
	rel := stored
	if target.rel != "" {
		rel = path.Join(target.rel, stored)
	}
	return &Uploaded{Name: safeName, Path: rel, Size: written}, nil
}
