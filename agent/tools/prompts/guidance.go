package prompts

const (
	ReadToolGuidance = `Read guidance:
- Prefer Read over shell commands (cat/head/tail/sed) when reading files.
- Read multiple independent files in parallel in the same response; do not re-read a file whose contents are already in context and unchanged.
- Output lines are prefixed with their 1-based line number and a tab ("<line>\t<content>"); strip that prefix and preserve exact text including indentation when editing.
- For large files, read a bounded range with offset/limit instead of the whole file.
- Read only reads files: directory paths are rejected; use Glob/Grep to locate paths first.
- Once a Read returns the content that directly answers the task, stop and answer or act; do not run confirmation searches.`

	EditToolGuidance = `Edit guidance:
- Read the relevant test file(s) and implementation in parallel before editing when fixing a bug.
- For multiple non-overlapping replacements in the same file, combine them into one Edit call (use hunks or replace_all when appropriate) instead of one call per replacement.
- For independent files (e.g. a multi-file rename), issue the Edit calls together in one response.
- Preserve exact indentation and whitespace from the Read output (line numbers are not part of the content).
- Edits fail if old_string is not unique; use the smallest old_string that uniquely identifies the span (often 2–4 adjacent lines).
- Use replace_all only when renaming or repeating identical replacements across the file.
- After a successful edit, do not read the file back to verify; the success message is authoritative.`

	WriteToolGuidance = `Write guidance:
- Use Write only for new files or complete rewrites; prefer Edit for partial changes.
- Read first if the file already exists and you are not replacing it entirely.
- Parent directories are created automatically; no need to mkdir first.`

	DirExistsGuidance = `If the target directory already exists, write files directly with the Write tool (do not run mkdir or re-check existence unless you have a specific reason).`
)
