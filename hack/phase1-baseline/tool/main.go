// Command phase1-baseline validates the results the Phase 1 baseline measured
// and compares two measured runs.
//
//	phase1-baseline validate <results-dir> [--profile smoke|full]
//	phase1-baseline compare <baseline-dir> <candidate-dir> [--json <file>] [--strict] [--require-comparable]
//
// validate fails when a result is malformed, records a failed check or, for the
// full profile, does not cover every size.
//
// compare reports every metric of every workload both runs measured the same
// way and flags the thresholds a candidate crossed; see docs/phase1-baseline.md.
// --require-comparable rejects different environments and unmatched workloads.
// By default it exits 0 on flags, because timings are noisy and a runner is not a
// benchmark machine. With --strict it exits 1 when a comparable comparison
// flags anything, or when the two runs are not comparable: use it for
// before/after runs on one machine.
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/argoproj/argo-workflows/v4/hack/phase1-baseline/harness"
)

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "phase1-baseline:", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	if len(args) == 0 {
		return usage()
	}
	switch args[0] {
	case "validate":
		return validate(args[1:])
	case "compare":
		return compare(args[1:])
	default:
		return usage()
	}
}

// valueOptions are the options that take a value; every other option stands alone.
var valueOptions = map[string]bool{"--profile": true, "--json": true}

// split separates the options from the positional arguments, so an option may
// follow the directory it applies to: go run passes the arguments as given.
func split(args []string) (options, positional []string) {
	for i := 0; i < len(args); i++ {
		if !strings.HasPrefix(args[i], "-") {
			positional = append(positional, args[i])
			continue
		}
		options = append(options, args[i])
		if valueOptions[args[i]] && i+1 < len(args) {
			i++
			options = append(options, args[i])
		}
	}
	return options, positional
}

func usage() error {
	return fmt.Errorf("usage: phase1-baseline validate <results-dir> [--profile smoke|full]\n" +
		"       phase1-baseline compare <baseline-dir> <candidate-dir> [--json <file>] [--strict] [--require-comparable]")
}

func validate(args []string) error {
	flags := flag.NewFlagSet("validate", flag.ContinueOnError)
	profile := flags.String("profile", harness.Smoke, "profile the results must have measured: smoke or full")
	options, positional := split(args)
	if err := flags.Parse(options); err != nil {
		return err
	}
	if len(positional) != 1 {
		return usage()
	}
	if *profile != harness.Smoke && *profile != harness.Full {
		return fmt.Errorf("--profile must be %s or %s", harness.Smoke, harness.Full)
	}
	dir := positional[0]
	if err := harness.ValidateDir(dir, *profile); err != nil {
		return err
	}
	for _, component := range harness.Components {
		r, err := harness.Read(dir, component)
		if err != nil {
			return err
		}
		checks := 0
		for i := range r.Workloads {
			checks += len(r.Workloads[i].Checks)
		}
		fmt.Printf("%s: %d workloads, %d correctness checks, revision %s\n", r.Component, len(r.Workloads), checks, r.Revision.Tested)
	}
	fmt.Printf("%s: a valid %s run\n", filepath.Clean(dir), *profile)
	return nil
}

func compare(args []string) error {
	flags := flag.NewFlagSet("compare", flag.ContinueOnError)
	out := flags.String("json", "", "also write the comparison to this file")
	requireComparable := flags.Bool("require-comparable", false, "fail on incompatible runs or unmatched workloads, not timing flags")
	strict := flags.Bool("strict", false, "exit 1 when a comparable comparison flags anything, or when the runs are not comparable")
	options, positional := split(args)
	if err := flags.Parse(options); err != nil {
		return err
	}
	if len(positional) != 2 {
		return usage()
	}
	c, err := harness.Compare(positional[0], positional[1])
	if err != nil {
		return err
	}
	if *out != "" {
		raw, err := json.MarshalIndent(c, "", "  ")
		if err != nil {
			return err
		}
		if err := os.WriteFile(*out, append(raw, '\n'), 0o644); err != nil {
			return err
		}
	}
	printComparison(c)
	if (*strict || *requireComparable) && len(c.Unmatched) != 0 {
		return fmt.Errorf("%d unmatched workloads", len(c.Unmatched))
	}
	switch {
	case !c.Comparable:
		fmt.Printf("\nnot comparable: %d reasons; nothing is flagged\n", len(c.Reasons))
		if *strict || *requireComparable {
			return fmt.Errorf("the runs are not comparable")
		}
	case len(c.Flags()) > 0:
		fmt.Printf("\n%d metrics crossed a threshold\n", len(c.Flags()))
		if *strict {
			return fmt.Errorf("%d metrics crossed a threshold", len(c.Flags()))
		}
	default:
		fmt.Println("\nno metric crossed a threshold")
	}
	return nil
}

func printComparison(c *harness.Comparison) {
	fmt.Printf("baseline  %s (%s, revision %s)\n", c.Baseline.Dir, c.Baseline.Profile, c.Baseline.Revision.Tested)
	fmt.Printf("candidate %s (%s, revision %s)\n", c.Candidate.Dir, c.Candidate.Profile, c.Candidate.Revision.Tested)
	for _, reason := range c.Reasons {
		fmt.Println("  " + reason)
	}
	for _, unmatched := range c.Unmatched {
		fmt.Println("unmatched: " + unmatched)
	}
	fmt.Printf("\n%-18s %-34s %-26s %12s %12s %8s  %s\n", "component", "workload", "metric", "baseline", "candidate", "change", "flag")
	for _, v := range c.Verdicts {
		mark := ""
		if v.Advisory {
			mark = " (advisory)"
		}
		fmt.Printf("%-18s %-34s %-26s %12s %12s %7.1f%%  %s%s\n",
			v.Component, truncate(v.Workload+"["+v.Dimensions+"]", 34), truncate(v.Metric+" ("+v.Unit+")", 26),
			number(v.Baseline), number(v.Candidate), 100*v.Change, v.Flag, mark)
	}
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n-1] + "…"
}

func number(v float64) string {
	return strconv.FormatFloat(v, 'f', -1, 64)
}
