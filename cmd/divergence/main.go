// Command divergence compares two terminal recordings.
//
// It answers one question: "this passed on my machine and failed in CI — where
// did the two runs stop agreeing?"
package main

import (
	"flag"
	"fmt"
	"os"
	"strings"

	"github.com/newoninja/divergence/internal/cast"
	"github.com/newoninja/divergence/internal/diff"
)

const usage = `divergence — diff two terminal recordings

usage:
  divergence diff <a.cast> <b.cast>   find where two runs stopped agreeing
  divergence render <a.cast>          replay a recording and print the screen
  divergence steps <a.cast>           show how a recording was segmented

flags:
  -context N   lines of context around each difference (default 2)
  -full        show every step, not only the ones that differ
  -no-color    plain output

Recording is asciinema's job:
  asciinema rec local.cast -c "make test"

Exit status is 1 when the recordings differ, which makes this usable in CI.
`

var (
	color   = true
	context = 2
	full    = false
)

func main() {
	flag.IntVar(&context, "context", 2, "lines of context")
	flag.BoolVar(&full, "full", false, "show every step")
	noColor := flag.Bool("no-color", false, "disable colour")
	flag.Usage = func() { fmt.Fprint(os.Stderr, usage) }
	flag.Parse()

	if *noColor || os.Getenv("NO_COLOR") != "" {
		color = false
	}

	args := flag.Args()
	if len(args) == 0 {
		fmt.Fprint(os.Stderr, usage)
		os.Exit(2)
	}

	switch args[0] {
	case "diff":
		if len(args) != 3 {
			fmt.Fprint(os.Stderr, usage)
			os.Exit(2)
		}
		os.Exit(runDiff(args[1], args[2]))
	case "render":
		if len(args) != 2 {
			fmt.Fprint(os.Stderr, usage)
			os.Exit(2)
		}
		os.Exit(runRender(args[1]))
	case "steps":
		if len(args) != 2 {
			fmt.Fprint(os.Stderr, usage)
			os.Exit(2)
		}
		os.Exit(runSteps(args[1]))
	default:
		fmt.Fprint(os.Stderr, usage)
		os.Exit(2)
	}
}

func load(path string) (*cast.Session, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	c, err := cast.Parse(f)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return cast.Replay(c), nil
}

func runDiff(leftPath, rightPath string) int {
	left, err := load(leftPath)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	right, err := load(rightPath)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}

	result := diff.Compare(left, right)

	fmt.Println()
	fmt.Printf("  %s   %s\n", bold("─"), dim(leftPath))
	fmt.Printf("  %s   %s\n", bold("+"), dim(rightPath))
	fmt.Println()

	if !result.Precise {
		fmt.Println(dim("  note: no shell-integration markers found, so commands were"))
		fmt.Println(dim("        detected by matching prompts. Segmentation is a guess."))
		fmt.Println()
	}

	if result.Identical() {
		fmt.Printf("  %s the two runs produced identical output across %d steps\n\n",
			green("✓"), len(result.Steps))
		return 0
	}

	first := result.Steps[result.FirstDivergence]
	label := first.Command()
	fmt.Printf("  %s the runs agreed for %s, then diverged at %s\n",
		red("✗"),
		plural(result.FirstDivergence, "step"),
		bold(label))
	fmt.Println()

	for i, step := range result.Steps {
		if !full && step.Identical() && i != result.FirstDivergence {
			continue
		}
		printStep(i, step)
	}

	return 1
}

func printStep(index int, step diff.StepDiff) {
	switch step.Op {
	case diff.OpDelete:
		fmt.Printf("  %s  %s %s\n", dim(fmt.Sprintf("%3d", index+1)),
			red("only in the first run:"), step.Command())
		return
	case diff.OpInsert:
		fmt.Printf("  %s  %s %s\n", dim(fmt.Sprintf("%3d", index+1)),
			green("only in the second run:"), step.Command())
		return
	}

	status := green("same")
	if !step.Identical() {
		status = red("differs")
	}
	fmt.Printf("  %s  %s  %s\n", dim(fmt.Sprintf("%3d", index+1)), bold(step.Command()), status)

	if step.Left != nil && step.Right != nil &&
		step.Left.HasExit && step.Right.HasExit &&
		step.Left.ExitCode != step.Right.ExitCode {
		fmt.Printf("       %s exit %d → %d\n", red("status:"), step.Left.ExitCode, step.Right.ExitCode)
	}

	if step.Identical() {
		return
	}

	printEdits(step.Edits)
	fmt.Println()
}

func printEdits(edits []diff.LineEdit) {
	// Only show changed lines and a little context around them; a build log is
	// thousands of lines and almost all of them are the same.
	show := make([]bool, len(edits))
	for i, e := range edits {
		if e.Op == diff.OpEqual {
			continue
		}
		for j := i - context; j <= i+context; j++ {
			if j >= 0 && j < len(edits) {
				show[j] = true
			}
		}
	}

	skipping := false
	for i, e := range edits {
		if !show[i] {
			if !skipping {
				fmt.Printf("       %s\n", dim("⋮"))
				skipping = true
			}
			continue
		}
		skipping = false

		switch e.Op {
		case diff.OpEqual:
			fmt.Printf("       %s\n", dim("  "+e.Left))
		case diff.OpDelete:
			fmt.Printf("       %s\n", red("- "+e.Left))
		case diff.OpInsert:
			fmt.Printf("       %s\n", green("+ "+e.Right))
		}
	}
}

func runRender(path string) int {
	session, err := load(path)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	fmt.Println(strings.Join(session.Lines, "\n"))
	return 0
}

func runSteps(path string) int {
	session, err := load(path)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 2
	}

	kind := "guessed from prompts"
	if session.Precise {
		kind = "exact, from shell-integration markers"
	}
	fmt.Printf("\n  %d steps (%s)\n\n", len(session.Steps), dim(kind))

	for i, step := range session.Steps {
		status := ""
		if step.HasExit {
			if step.ExitCode == 0 {
				status = green(" ✓")
			} else {
				status = red(fmt.Sprintf(" ✗ %d", step.ExitCode))
			}
		}
		fmt.Printf("  %s  %s%s %s\n",
			dim(fmt.Sprintf("%3d", i+1)),
			step.Command,
			status,
			dim(fmt.Sprintf("(%d lines)", len(step.Lines))))
	}
	fmt.Println()
	return 0
}

func plural(n int, word string) string {
	if n == 1 {
		return fmt.Sprintf("%d %s", n, word)
	}
	return fmt.Sprintf("%d %ss", n, word)
}

func paint(code, s string) string {
	if !color {
		return s
	}
	return "\x1b[" + code + "m" + s + "\x1b[0m"
}

func dim(s string) string   { return paint("2", s) }
func bold(s string) string  { return paint("1", s) }
func red(s string) string   { return paint("31", s) }
func green(s string) string { return paint("32", s) }
