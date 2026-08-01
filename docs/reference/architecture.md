# Architecture

A map of how Vibrator is put together internally, for contributors and the curious. The
code is a single Go module (`github.com/wlame/vibrator`) with a thin `main` and an
`internal/` tree of focused packages.

## Module map

| Package | Responsibility |
|---------|----------------|
| `cmd/vibrate` | Thin `main` — wires the Cobra root command. |
| `internal/cli` | Every subcommand in its own file (run, build, wizard, extensions, …). |
| `internal/app` | The orchestrator. The full decision tree: load pin → flags → wizard → validate → save → resolve specs → readiness checks → local-LLM startup → build/run/exec. Topmost package; imports everything below. |
| `internal/launchtarget` | The `Target` type selecting what `vibrate` exec's inside the container: the harness's own CLI, or a plain shell. |
| `internal/volumeset` | Assembles the complete docker bind-mount set for a container launch (workspace, harness host mounts, optional auto-detected mounts, GPG agent socket, docker socket, user `--mount` entries). |
| `internal/containerenv` | Assembles the complete environment-variable set for `docker run` / `docker exec` (harness auth, LLM vars, extension auth, `[identity]` override, YOLO override). |
| `internal/containerctl` | Container-lifecycle mechanics: build the image, exec into a running container, wait for entrypoint readiness, resolve the launch argv. |
| `internal/harnesslogin` | Mechanics of a harness's `--login` flow: run the login command, scrape the OAuth URL, write auth state back to the host. |
| `internal/containeruser` | Resolves the container's Linux username and the host UID/GID at creation time. |
| `internal/wizard` | The [charmbracelet/huh](https://github.com/charmbracelet/huh) form chain with adaptive gating. |
| `internal/config` | The `.vb` TOML loader/writer and the `Pin` struct. |
| `internal/harness` | The `Harness` interface + one implementation per built-in agent. |
| `internal/feature` | Base features and the topological dependency resolver. |
| `internal/profile` | The minimal/backend/frontend/full bundles over features. |
| `internal/extensions` | Markdown + YAML-frontmatter loader for the per-harness catalogue. |
| `internal/dockerfile` | The deterministic five-stage Dockerfile generator + build context. |
| `internal/docker` | A `Client` interface over the `docker` CLI (production + mock). |
| `internal/runtime` | Docker socket auto-detection across runtimes. |
| `internal/workspace` | Variant fingerprint, image/container/hostname naming. |
| `internal/integration` | Integration registry + runtimes (process / docker / compose) + [serena](../integrations/serena.md)/[claude-mem](../integrations/claude-mem.md). |
| `internal/hostprobe` | Scans the host for installed harness plugins. |
| `internal/prereq` | Host-side prereq verifiers/bootstrappers (HTTP/command/file probes; claude-mem). |
| `internal/localprovider` | Ollama / LM Studio lifecycle. |
| `internal/pinned` | The single source of truth for every external download vibrator bakes into an image: exact version + hardcoded SHA-256 checksum per architecture. |
| `internal/mount` | Parses, validates, and fingerprints `--mount` / `.vb mounts` entries. Pure — no `internal/docker` import. |
| `internal/lockfile` | `flock(2)`-based advisory lock serializing the mutating setup phase per workspace. |
| `internal/hooktools` | Detects when a Claude Code hook shells out to a tool the resolved image won't provide. |

The catalogue (`extensions/`) and runtime scripts/shells (`templates/`) are
[embedded](#embedded-assets) into the binary.

## The orchestration flow

```mermaid
flowchart TD
    A[load .vb + workspace root] --> B[apply CLI flag overrides]
    B --> C{harness set?}
    C -- no --> D[run wizard]
    C -- yes --> E
    D --> E[validate pin]
    E --> F[persist .vb + gitignore]
    F --> G[resolve dockerfile + workspace specs]
    G --> H[fingerprint → image tag + container name]
    H --> I[integration readiness checks]
    I --> J[ensure local LLM provider running]
    J --> K[resolveAndLaunch: build / run / exec]
```

Each step is a small function in `internal/app`. The terminal operations (build, run, exec,
login) are indirection seams, so the decision logic can be unit-tested against a mock
`docker.Client` without touching a real daemon.

## Key design decisions

| Decision | Choice | Why |
|----------|--------|-----|
| Docker integration | Shell out to the `docker` CLI | No SDK dependency; works with any Docker-compatible runtime. |
| `.vb` format | TOML (`BurntSushi/toml`) | Human-readable, hand-editable, stable diffs. |
| Extensions format | Markdown + YAML frontmatter, one file per item | "Add a plugin" is a docs change, not Go code. |
| Harness extensibility | Built-in Go interface | A new harness is a reviewed PR; the surface stays small and typed. |
| Wizard | `charmbracelet/huh`, gated step-by-step | Skips anything already supplied via flags/pin. |
| Variant identity | SHA-256 prefix over the canonical spec | Order-independent, reproducible image/container naming. |
| Container reuse | Single-path workspace mount + label-driven discovery | Paths match host; objects are discoverable and prunable. |
| Determinism | Byte-identical Dockerfile per spec | Golden tests, content fingerprints, inspectable builds. |
| Release | Manual GitHub UI release → CI attaches assets | Per-platform binaries + checksums uploaded on publish; notes stay hand-written. |

## Embedded assets

Two `embed.FS` trees are compiled into the binary:

- **`extensions/`** — the per-harness catalogue (`<harness>/<id>.md`), loaded by
  `internal/extensions`.
- **`templates/`** — shell rc files (`shells/`) and runtime scripts (`scripts/`:
  `entrypoint.sh`, `claude-exec.sh`, `welcome.sh`), extracted into the
  [build context](../lifecycle/build.md#the-build-context).

Consistency tests guard these — e.g. every registered harness must have an `extensions/`
directory, every entry's `deps.features` must resolve, and the `ecc-*` commit pins must
agree.

## Adding things

| To add… | Do… |
|---------|-----|
| an extension / MCP / skill | drop a `.md` file under `extensions/<harness>/` |
| a harness | implement the `Harness` interface + register it (PR) |
| a feature | append a `Feature` (with Dockerfile fragment) to the registry |
| an integration | add a descriptor that self-registers, with `LaunchChecks` |

## Related pages

- [What happens on build](../lifecycle/build.md) / [on start](../lifecycle/startup.md).
- [Harnesses](../guides/harnesses.md) · [Features](features.md) ·
  [Extensions](../guides/extensions.md) · [Integrations](../guides/integrations.md).
