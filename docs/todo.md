# To do

Work that is agreed but not yet done, grouped by the part of the system it touches. Ideas that still need planning go under **Ideas** until they are broken down into the sections above. Terms are as defined in `GLOSSARY.md`.

## Maître Server

The agent on every Node (`server/`).

- **A move reports every step, and checks the copy itself.** A move between Drives sat at 100% for minutes after the copy (user, 2026-12-06). It was not hung. After the copy, `rsync()` in `server/internal/files/files.go` runs a second `rsync -c` pass that reads both copies in full, and then `os.RemoveAll` deletes the original. Neither step updates the job, and the job has no field saying which step it is on. Two more problems: `rsync -c` re-copies a file that does not match and still reports success, so a bad Drive or cable never surfaces; and the copy was just written, so the check may read much of it from memory rather than the Drive.
  - Each job reports its phase: counting, copying, verifying, owning, removing (see API). A rename reports only the phases it runs.
  - Replace the `rsync -c` pass with a check in Go. It reads each original and copy side by side and compares hashes (xxh3). It drops the copy from the page cache first (`posix_fadvise` `DONTNEED`), so it reads what is on the Drive. It confirms every file, folder and link arrived with the same size. It reports bytes and files checked, names the file being checked, and stops on Cancel, keeping the original. On a mismatch it copies that file once more and checks it again; if it still differs, the job fails naming the file and the original is kept.
  - Remove the original by walking it and counting files removed against the count taken before the copy, instead of one silent `os.RemoveAll`.
  - A move handed to another Node shows the destination Node's phases, not a bare wait.
  - Estimate each phase's time, so the Console can size the bar (below). A phase takes `files × c + bytes ÷ r`. Until a phase has run, use these starting figures, picking hard drive or SSD from the Drive's `rotational` and `transport`, and the slower of the source and destination:

    | Phase | c, hard drive | c, SSD / NVMe | r |
    |---|---|---|---|
    | Counting | 0.5 ms | 30 µs | none |
    | Copying | 3 ms | 0.3 ms | 150 MB/s hard drive, 450 MB/s SATA SSD, 1.5 GB/s NVMe, 110 MB/s to another Node |
    | Verifying | 1 ms | 0.1 ms | as copying |
    | Owning | 50 µs | 30 µs | none |
    | Removing | 0.3 ms | 50 µs | 1 s per 100 GB |

    These are middle values from general experience, not measured on the user's hardware, and stay as they are. Counting has no file count until it is done, so it is shown as a stripe with no fill and the other phases are sized when it finishes. Once a phase is running, its own measured rate replaces the starting figure for the rest of it; a finished phase keeps the time it really took. Examples, hard drive to hard drive: one 50 GB file is about half copying and half verifying, the rest nearly nothing; 100,000 files of 10 KB is about 8% counting, 54% copying, 28% verifying, 3% owning and 8% removing.
  - Tests: verifying reports progress; an altered copy fails the job and keeps the original; Cancel while verifying keeps the original; removal reports files removed; the estimate gives the two examples above.
  - Record as decision 331 in `docs/v1-build-order.md`, beside 277–280.

## Image

The bootc image, its units and updates (`image/`).

## API

The Protobuf schema between the Console and Nodes (`api/`).

- **`Job` gains its phases.** In `api/maitre/v1/files.proto`, a `repeated JobPhase phases` on `Job`: each with its name (counting, copying, verifying, owning, removing), state (waiting, running, done), files and bytes done and in all, and the estimated and elapsed milliseconds the Server works out (see Maître Server). A Server that sends none keeps today's display.

## Maître Desktop

The Tauri shell and the Console (`desktop/`).

- **A move's progress bar is split into its phases.** In the Jobs list (`app/FilesTab.tsx`, `Jobs`), one bar made of a segment per phase, each as wide as its share of the job's estimated time and labelled ("Verifying 41 GB of 120 GB"), so a copy at 100% plainly leaves a verification pass to come. A segment fills by its own phase's progress, so it never goes backwards. The widths follow the Server's estimates as they change, but at most every 5 seconds and animated, so the bar adjusts to the real mix of files without jumping. Show the time left beside it. A job from an older Server keeps today's single bar. A test that each phase's segment and label render.

- **Say how long this Node takes to update.** The Update confirmation says "A Node normally takes under a minute" (`app/NodeDetails.tsx`), which is wrong: a real update stages and reboots, and takes several minutes. "Stop for a minute or two" (`NodeDetails.tsx`, `app/NodesTab.tsx`) is the same guess. Each Node already keeps its `UpdateRun` history, with start and end times and an outcome. Use the average of its recent `OUTCOME_UPDATED` runs ("usually about 6 minutes"), and keep a plain fallback, without a number, for a Node with no finished update yet. To decide: the average or the median, how many runs to count, and whether a progress view should show the elapsed time against it.

## Catalog

The Catalog entries and their format (`catalog/`, Onfire7/maitre-catalog).

- **Add lawn** ([pingdotgg/lawn](https://github.com/pingdotgg/lawn), MIT, lawn.video): video review for creative teams, a self-hosted stand-in for Frame.io. It is not ready to package as it is. It deploys only to Vercel with a hosted Convex backend, ships no container image or Compose file, and its `.env.example` expects Clerk (sign-in), Stripe and Autumn (billing), Mux and Chunkify (video), and an S3 bucket. An entry needs a self-hosted Convex backend as a component, a local S3 store (or a volume) for the videos, and a way to run without Stripe and Autumn. Clerk and Mux are hosted services with no self-hosted version, so check first whether the app can run without them; if it can't, the entry needs a fork or an upstream change.

## CI and tooling

GitHub Actions, the QEMU checks, `make` targets and the `maitre` development subcommands.

## Ideas

### Service commands

A Catalog entry can declare commands, and each one appears in that Service's menu in the Console. Choosing one opens a terminal, instead of a Page, running that command in the right container of the Service. This is for setup and maintenance that an app only offers from its command line: making a pairing code, resetting an admin password, running a migration or a cleanup.

A sketch of the manifest field, beside `pages:`:

```yaml
commands:
  - name: pair                 # [a-z0-9-], unique within the entry
    label: Make a pairing code # what the menu calls it
    component: server          # which container; required when the entry has components
    run: [app, pair, --new]    # argv, not a shell string
```

To work out before this is broken down:

- **Interactive or not.** A real terminal (a PTY, keystrokes in, output streamed out, resize) or only streamed output? Some admin tools prompt for input, so a terminal is the likely answer. That needs a streaming RPC, which none of the Service RPCs are yet.
- **Which RPC.** It would be a new Service RPC that runs an entry's declared command by name. The Console never sends a command line, so this is not a general exec, and it is not `DebugExec`, which only debug builds have. Following the "Console vs older Nodes" rule, a Node without the RPC hides the menu items instead of failing.
- **Arguments.** Fixed argv only, or prompts filled from a small form (like `settings:`) before the terminal opens?
- **Where the terminal lives.** A Console view in the Service's area, next to its Pages, with a terminal component in the Desktop. What happens on close: the command is killed, or it keeps running and you can come back to it?
- **The container's state.** The command runs only while the Service is running. Show the item disabled, with the reason, when it is stopped?
- **Trust.** The commands come from the signed Catalog bundle, the same as the rest of the entry. A free-form shell into a container is a separate decision and not part of this. It weakens "a Node is not an administrator" (ADR 0008) and is a root channel for any container with a granted host mount.
- **Custom Services.** Can a user add their own commands in Setup, the way they can override other options?

### A Claude-powered video editing Service

Create a video editing Service that uses Claude to do the editing. Nothing is planned yet. To work out: what the person asks for and how (a chat beside a timeline, or edits described in plain words), what Claude actually drives (ffmpeg, or an existing editor's project format), whose Claude account and API key it uses, and where the footage lives (a shared folder, so the Service works on files other Services can already see). The T3 Code entry already runs Claude Code inside a Service, which may be a starting point.
