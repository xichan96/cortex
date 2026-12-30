package fs

import (
	"context"
	_ "embed"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/xichan96/cortex/agent/tools/prompts"
	"github.com/xichan96/cortex/agent/types"
)

type WriteTool struct {
	workspace string
	// observe enables the read-before-write policy: overwriting an existing
	// file requires this session to have read it first. Off by default.
	observe bool
}

func NewWriteTool(workspace string) types.Tool {
	return &WriteTool{workspace: defaultWorkspace(workspace)}
}

// NewObservingWriteTool returns a Write tool that refuses to overwrite a file
// this session has not read (see ObservationStore).
func NewObservingWriteTool(workspace string) types.Tool {
	return &WriteTool{workspace: defaultWorkspace(workspace), observe: true}
}

func (t *WriteTool) Name() string {
	return "Write"
}

//go:embed write.txt
var writeDescription string

func (t *WriteTool) Description() string {
	return strings.TrimSpace(writeDescription + "\n\n" + prompts.WriteToolGuidance + "\n\n" + prompts.DirExistsGuidance)
}

func (t *WriteTool) Schema() map[string]interface{} {
	return schemaObject(map[string]interface{}{
		"file_path": map[string]interface{}{"type": "string", "description": "The path to the file to write (workspace-relative paths are preferred)"},
		"content":   map[string]interface{}{"type": "string", "description": "The content to write to the file"},
	}, []string{"file_path", "content"})
}

func (t *WriteTool) Execute(ctx context.Context, input map[string]interface{}) (interface{}, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	path := pathArg(input)
	if path == "" {
		return nil, errors.New("file_path is required")
	}
	content, ok := input["content"].(string)
	if !ok {
		return nil, errors.New("content is required")
	}
	safePath, err := SafePath(ctx, t.workspace, path)
	if err != nil {
		return nil, err
	}
	unlock := lockPathMutation(safePath)
	defer unlock()
	existed := false
	info, err := os.Stat(safePath)
	switch {
	case err == nil:
		if info.IsDir() {
			return nil, fmt.Errorf("path is a directory, not a file: %s", path)
		}
		existed = true
	case !os.IsNotExist(err):
		return nil, err
	}
	if t.observe {
		if err := checkWriteObservation(ctx, safePath, path, existed); err != nil {
			return nil, err
		}
	}
	if err := os.MkdirAll(filepath.Dir(safePath), 0755); err != nil {
		return nil, err
	}
	perm := os.FileMode(0o644)
	if existed {
		perm = info.Mode().Perm()
	}
	if err := atomicWriteFile(safePath, []byte(content), perm); err != nil {
		return nil, err
	}
	recordFileWrite(safePath, []byte(content))
	if t.observe {
		fsObservations.recordWrite(ctx, safePath, []byte(content))
	}
	if existed {
		return fmt.Sprintf("The file %s has been updated successfully.", path), nil
	}
	return fmt.Sprintf("File created successfully at: %s", path), nil
}

func (t *WriteTool) Metadata() types.ToolMetadata {
	return metadataFSInvalidating("Write")
}
