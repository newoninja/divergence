# divergence

**Diff two terminal recordings.**

asciinema records terminal sessions. Nothing diffs them. So "this passed on my
machine and failed in CI — where did the two runs stop agreeing?" is a question
nobody can answer except by scrolling two logs side by side.

```
$ divergence diff local.cast ci.cast

  ─   local.cast
  +   ci.cast

  ✗ the runs agreed for 1 step, then diverged at $ npm run build

    2  $ npm run build  differs
         100%
       - ✓ compiled 84 files in 3.2s
       + ✓ compiled 84 files in 11.7s

    3  $ npm test  differs
       status: exit 0 → 1
         PASS  src/queue.test.ts
       - PASS  src/retry.test.ts
       + FAIL  src/retry.test.ts
       +   ● retries give up after 3 attempts
       +     Expected: 3
       +     Received: 4

       - Tests:  41 passed, 41 total
       + Tests:  40 passed, 1 failed, 41 total
```

Try it: `go run ./cmd/divergence diff testdata/local.cast testdata/ci.cast`

Exit status is 1 when the recordings differ, so it works in CI.

---

## Why this isn't `diff a.log b.log`

**The bytes in a recording are not what the user saw.** They are instructions
for producing what the user saw, and two runs that displayed exactly the same
thing can share almost no bytes:

- A progress bar redrawn with `\r` versus one redrawn with `\x1b[1G`.
- Colour emitted as `\x1b[31m` in one run and `\x1b[0;31m` in the other — or
  not at all, because CI isn't a TTY.
- A spinner that happened to stop on a different frame.

`diff` reports all of that. In the example above, the two builds drew their
progress bars with completely different escape sequences and the report says
nothing about it, because on screen they were identical. The only thing it
reports from that step is `3.2s` → `11.7s`, which is the thing you'd want to
know.

So the bytes have to be interpreted, which means a real terminal emulator.

### The emulator

`internal/vt` is a VT100/xterm implementation: an escape-sequence parser and the
screen model it drives.

The parser follows the state machine [Paul Williams derived from the DEC VT500
series](https://vt100.net/emu/dec_ansi_parser). Its virtue is that it's
**total** — every byte in every state has a defined transition. A recording of a
crashed program is full of truncated sequences, and a parser that wedges on one
turns everything after it into garbage. There's a test feeding it bare escapes,
unterminated OSC strings, absurd parameters and invalid UTF-8, asserting it
recovers every time.

It's incremental, because a recording event can end mid-sequence. `\x1b[3` in
one event and `1m` in the next is normal. A test renders the same input at chunk
sizes 1 through 17 and asserts the screen is identical every time.

The screen model does the things that quietly matter:

- **Deferred wrap.** A character in the last column doesn't move the cursor
  until the *next* character arrives. Getting this wrong inserts a blank line
  after every full-width line — a classic emulator bug, and downstream it's diff
  noise on every wrapped line.
- **Scrollback.** A build log is mostly scrollback; only looking at the visible
  grid would compare the last 24 lines of two logs and call it a day. Only
  full-screen scrolls capture, so a pager or a TUI pane redrawing itself doesn't
  fill the log with frames.
- **Attributes separate from content.** Colour lives on the cell but isn't part
  of the comparison.

---

## Why alignment, not just a line diff

Diffing rendered lines directly works and produces an answer nobody can use. If
the second run executed one extra command near the top, a line diff reports
everything after it as different — it has no notion that the two runs were doing
different *things*, only that the text stopped lining up.

So commands are aligned first, with a Myers edit script over command lines. Then
each matched pair's output is diffed independently. There's a test for exactly
this: an extra `make generate` in one run must be reported as one inserted step
and must leave the other two matching.

Commands are normalised before alignment, because a command recorded on a laptop
and one recorded in CI differ in prompt, working directory and user, and none of
that is the command:

```
owen@laptop:~/proj$ make test   →   make test
root@ci-runner:/build# make test →   make test
```

### Finding the commands

If your shell emits **OSC 133** shell-integration markers, segmentation is
exact — the shell is telling you where each command starts, where its output
begins, and what it exited with. That's how the example above knows
`exit 0 → 1`.

Without them there's a prompt-matching heuristic, and the report says so
explicitly rather than presenting a guess as fact:

```
  note: no shell-integration markers found, so commands were
        detected by matching prompts. Segmentation is a guess.
```

Most modern shells support OSC 133. In bash:

```bash
PS0='\e]133;C\a'
PS1='\e]133;A\a'$PS1'\e]133;B\a'
PROMPT_COMMAND='printf "\e]133;D;%s\a" "$?"'
```

---

## Usage

```
divergence diff <a.cast> <b.cast>   find where two runs stopped agreeing
divergence render <a.cast>          replay a recording and print the screen
divergence steps <a.cast>           show how a recording was segmented

  -context N   lines of context around each difference (default 2)
  -full        show every step, not only the ones that differ
  -no-color    plain output
```

Recording is asciinema's job — it already does it well, the format is stable,
and there are years of recordings sitting in it:

```bash
asciinema rec local.cast -c "make test"
```

A useful CI shape: record the pipeline, and diff against a known-good recording.

```bash
asciinema rec ci.cast -c "make test"
divergence diff baseline.cast ci.cast || echo "behaviour changed"
```

## Install

```bash
go install github.com/newoninja/divergence/cmd/divergence@latest
```

No dependencies outside the standard library.

```bash
go test ./...    # 20 tests
```

## What it doesn't do

- **It doesn't record.** asciinema does that, and reimplementing PTY capture to
  produce the same format would be work with no payoff.
- **No sixel, ReGIS or other DCS graphics.** Those sequences are parsed and
  discarded. They carry no text content, which is what's being compared.
- **Alternate screen buffer isn't modelled separately.** A full-screen TUI
  renders into the same grid, which is fine for comparing final state and wrong
  if you wanted to diff a vim session. Diffing vim sessions is not what this is
  for.
- **Timing isn't compared.** Two runs where one took twice as long are
  identical to this tool unless the output says so. Wall-clock time is the least
  reproducible thing about a build and comparing it would produce a difference
  on every single run.

## License

MIT © Owen Spain
