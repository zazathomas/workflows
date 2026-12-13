// Command phase4-pairs is the peer harness behind hack/phase4-pairs.sh.
//
// Each subcommand is one real fork component, compiled from the source tree
// that contains this file: a PostgreSQL broker, the argo-server runner-fleet
// handler, or the runner client. The script builds the same harness twice,
// once from the current worktree and once from the pinned previous fork
// revision, then runs current and previous peers against each other.
//
// The build revision is injected with -ldflags "-X main.buildRevision=...".
// A peer refuses to start when the injected revision is missing or does not
// match the revision its caller names, so a binary that lost its provenance
// cannot pass as evidence.
package main

import (
	"errors"
	"flag"
	"fmt"
	"os"
)

// buildRevision is set by the build, not by the caller.
var buildRevision string

func main() {
	if len(os.Args) < 2 {
		usage()
		os.Exit(2)
	}
	var err error
	args := os.Args[2:]
	switch os.Args[1] {
	case "routed":
		err = runRouted(args)
	case "broker":
		err = runBroker(args)
	case "server":
		err = runServer(args)
	case "runner":
		err = runRunner(args)
	case "fleetcheck":
		err = runFleetCheck(args)
	case "brokercheck":
		err = runBrokerCheck(args)
	case "jobcheck":
		err = runJobCheck(args)
	case "configcheck":
		err = runConfigCheck(args)
	case "dbinit":
		err = runDBInit(args)
	case "revision":
		if buildRevision == "" {
			err = errors.New("this binary carries no source revision; build it with hack/phase4-pairs.sh")
			break
		}
		fmt.Println(buildRevision)
	case "-h", "--help", "help":
		usage()
	default:
		usage()
		os.Exit(2)
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "phase4-pairs %s: %v\n", os.Args[1], err)
		os.Exit(1)
	}
}

func usage() {
	fmt.Fprintf(os.Stderr, `usage: phase4-pairs <command> [flags]

Real peers, each compiled from one source revision:
  broker      PostgreSQL broker with an HTTPS admin and runner API
  server      argo-server runner-fleet handler
  runner      runner client: enroll, claim, heartbeat, complete

Decoders used by the script, independent of the peer under test:
  fleetcheck  read the server fleet API and assert decoded values
  brokercheck read the broker admin fleet API and assert decoded values
  jobcheck    read the broker database and assert the stored completion
  configcheck parse a broker configuration with this revision's parser
  dbinit      create an isolated schema and print its DSN
  revision    print the revision compiled into this binary
`)
}

// checkRevision fails when the binary has no compiled revision or the caller
// names a different one.
func checkRevision(got string) error {
	if buildRevision == "" {
		return errors.New("this binary carries no source revision; build it with hack/phase4-pairs.sh")
	}
	if got == "" {
		return errors.New("a source revision is required; pass the revision this peer was built from")
	}
	if got != buildRevision {
		return fmt.Errorf("revision %q does not match the compiled revision %q", got, buildRevision)
	}
	return nil
}

func newFlagSet(name string) *flag.FlagSet {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	return fs
}
