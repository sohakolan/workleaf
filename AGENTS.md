# AGENTS.md

Guidance for AI agents working on Workleaf. Read `README.md` first for the project's intent.

## Project in one line

`wl` is a Go CLI that creates isolated workspaces of a project in `<project>-workleaf-space/<name>`, next to the project, using APFS copy-on-write clones, with optional hooks from `workleaf.conf`.

## Decisions already made (don't revisit without asking)

- **Name**: Workleaf. CLI binary: `wl`. Config file: `workleaf.conf`. Workspace folder: `<project>-workleaf-space/`.
- **Language**: Go, standard library first. No dependency for something a few lines can do.
- **Platform**: macOS (APFS) only for now. Linux comes later; don't add abstractions for it yet.
- **CoW mechanism**: APFS `clonefile(2)`. No FUSE, macFUSE, FUSE-T, FSKit or daemon. Workspaces are made of real files.
- **Location**: workspaces live next to the project, in `<project>-workleaf-space/<name>`. Names may contain `/`. Each workspace's marker xattr holds the absolute project path, which is how commands run inside it find the project.
- **Project root**: `wl init` creates `workleaf.conf`, which marks the root. Other commands walk up to the nearest `workleaf.conf`, like git with `.git`, skipping the cloned copies inside workspaces.

## Invariants (must always hold)

1. **The source project is never modified** by workspace operations.
2. **No `<project>/workleaf-space/` from older versions.** `findRoot` refuses to run while it exists, so it can never be cloned into a workspace.
3. **No file data is copied** on create. If cloning fails (for example on a non-APFS volume), fail with a clear error. Never fall back to a regular copy silently.
4. **A failed `create` leaves nothing behind**: if cloning or a `create` hook fails, delete the partial workspace.
5. **`rm` only deletes inside `<project>-workleaf-space/`.** Validate names: no `..`, no absolute paths, no empty segments.

## Config (`workleaf.conf`)

- INI-like format: `[create]` and `[remove]` sections, one `run = <command>` per line, executed in order. An empty `run =` followed by indented lines is one multi-line script (ends at the first non-indented line; common indentation removed).
- Each command runs with `sh -ec`, with the workspace as working directory.
- Environment: inherited, plus `WL_NAME`, `WL_PATH` (absolute workspace path) and `WL_SOURCE` (absolute project path).
- Stop at the first failing hook.
- `[status]` section: `run =` (one line or a block) whose output `wl status` / `wl info` print for the current workspace; `ignore = <pattern> [<pattern>...]` (space-separated; no "/" → matches any name; with "/" → matches from the root; a matched folder hides its content) and `ignore-gitignored = true|false` (delegated to `git check-ignore`, never reimplemented). It only filters what `wl status` / `wl info` list; disk usage always counts everything.

## Working conventions

- Keep it simple: minimum code that solves the problem, no speculative features or options.
- Every behavior that touches the file system gets a test, using a temporary directory. The key test: modifying a file in a workspace leaves the source unchanged.
- Run `go vet ./...` and `go test ./...` before considering a change done.
- Docs and code in English.

## Commits

Workflow:

1. Analyze the changes and propose a plan of atomic commits (message, reason, files). Wait for approval.
2. Then, one commit at a time:
   1. Check the index is clean (`git status --short`).
   2. Stage only the current commit (`git add <files>`).
   3. Check the index matches the announced commit exactly (`git diff --cached --stat`, `git status --short`).
   4. Commit: `git commit -m "type(scope): description"`.
3. When a file carries two intentions, split it with a patch applied via `git apply --cached` (`git add -p` is interactive and unusable). If the patch doesn't apply cleanly, let the user stage it.

Message format (mandatory): `<type>(<scope>): <description>`

- Types: `feat`, `fix`, `chore`, `refactor`. No other type.
- Scopes (mandatory): `front`, `back`, `docs`. In this project, the Go CLI is `back`.
- The description is always in English.
- Never mix intentions in one commit. Keep commits as small as possible while coherent.

The agent is allowed to run: `git status`, `git diff`, `git log`, `git show`, `git add <files>`, `git apply --cached`, `git restore --staged <files>`, `git commit`, `git push`.

The agent must never run: `git pull`, `git merge`, `git rebase`, `git reset --hard`, `git checkout .`, `git restore` on the working tree, `git stash`, or create/switch/delete a branch. It never stages more than one commit at a time.
