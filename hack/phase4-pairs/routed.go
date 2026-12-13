package main

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/argoproj/argo-workflows/v4/pkg/runner/api"
	"github.com/argoproj/argo-workflows/v4/runner"
	"github.com/argoproj/argo-workflows/v4/server/runnerfleet"
)

func lifecycleCheck(base, ns, pool, id string) error {
	c := http.Client{Timeout: 10 * time.Second}
	for _, step := range []struct {
		path, body       string
		active, draining bool
	}{{"drain", `{"draining":true}`, true, true}, {"drain", `{"draining":false}`, true, false}, {"revoke", "", false, true}} {
		res, err := c.Post(base+runnerfleet.PathPrefix+"/pools/"+ns+"/"+pool+"/workers/"+id+"/"+step.path, "application/json", strings.NewReader(step.body))
		if err != nil {
			return err
		}
		var worker struct {
			ID               string
			Active, Draining bool
		}
		err = json.NewDecoder(res.Body).Decode(&worker)
		_ = res.Body.Close()
		if err != nil || res.StatusCode != 200 || worker.ID != id || worker.Active != step.active || (step.active && worker.Draining != step.draining) {
			return fmt.Errorf("worker %s did not return the expected state (HTTP %d)", step.path, res.StatusCode)
		}
	}
	return nil
}

// route keeps a stable loopback service address. Fail over on connect only:
// never replay an in-flight mutation. TLS remains end-to-end for the broker.
func route(primary, standby string) (net.Listener, error) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	go func() {
		for {
			client, err := l.Accept()
			if err != nil {
				return
			}
			go func() {
				defer client.Close()
				for _, addr := range []string{primary, standby} {
					target, err := net.DialTimeout("tcp", addr, time.Second)
					if err != nil {
						continue
					}
					defer target.Close()
					go func() { _, _ = io.Copy(target, client); _ = target.Close() }()
					_, _ = io.Copy(client, target)
					return
				}
			}()
		}
	}()
	return l, nil
}

type process struct {
	cmd      *exec.Cmd
	url, dir string
}

func (p *process) stop() {
	if p.cmd != nil {
		_ = p.cmd.Process.Kill()
		_ = p.cmd.Wait()
		p.cmd = nil
	}
}
func startProcess(ctx context.Context, dir, kind, ready string, args ...string) (*process, error) {
	exe, err := os.Executable()
	if err != nil {
		return nil, err
	}
	cmd := exec.CommandContext(ctx, exe, append([]string{kind, "-state-dir", dir, "-revision", buildRevision, "-namespace", "phase4", "-pool", "route"}, args...)...)
	cmd.Stderr = os.Stderr
	if err = cmd.Start(); err != nil {
		return nil, err
	}
	p := &process{cmd: cmd, dir: dir}
	for i := 0; i < 300; i++ {
		if info, e := os.Stat(filepath.Join(dir, ready)); e == nil && info.Size() > 0 {
			raw, e := os.ReadFile(filepath.Join(dir, kind+".url"))
			if e == nil && len(raw) > 0 {
				p.url = string(raw)
				return p, nil
			}
		}
		time.Sleep(50 * time.Millisecond)
	}
	p.stop()
	return nil, fmt.Errorf("%s process did not become ready", kind)
}

// Run two independent broker and two independent fleet processes against one
// disposable schema. Stop the active processes after a signed claim and require
// the same addresses to serve a heartbeat, persisted result and fresh fleet read.
func runRouted(args []string) error {
	fs := newFlagSet("routed")
	dsn := fs.String("dsn", "", "disposable schema")
	image := fs.String("image", "", "test image")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *dsn == "" || *image == "" || buildRevision == "" {
		return errors.New("missing routed drill configuration")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()
	dir, err := os.MkdirTemp("", "phase4-service-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	key := make([]byte, 32)
	if _, err = rand.Read(key); err != nil {
		return err
	}
	if err = writeState(dir, "fixture", key); err != nil {
		return err
	}
	admin := api.RandomHex(32)
	common := []string{"-admin-token", admin, "-plugin-token", api.RandomHex(32), "-dsn", *dsn, "-fixture-key", filepath.Join(dir, "fixture")}
	a, err := startProcess(ctx, dir+"/a", "broker", "broker.submitted", append(common, "-submit", "-workflow-uid", "uid-route", "-workflow-name", "routed", "-node", "routed.remote", "-image", *image, "-output-param", "pairs")...)
	if err != nil {
		return err
	}
	defer a.stop()
	b, err := startProcess(ctx, dir+"/b", "broker", "join-token", common...)
	if err != nil {
		return err
	}
	defer b.stop()
	gateway, err := route(strings.TrimPrefix(a.url, "https://"), strings.TrimPrefix(b.url, "https://"))
	if err != nil {
		return err
	}
	defer gateway.Close()
	addr := "https://" + gateway.Addr().String()
	var ca []byte
	for _, p := range []*process{a, b} {
		raw, e := os.ReadFile(p.dir + "/broker.ca")
		if e != nil {
			return e
		}
		ca = append(ca, raw...)
	}
	if err = writeState(dir, "ca", ca); err != nil {
		return err
	}
	serverArgs := []string{"-broker-url", addr, "-token", admin, "-ca", dir + "/ca"}
	x, err := startProcess(ctx, dir+"/x", "server", "server.url", serverArgs...)
	if err != nil {
		return err
	}
	defer x.stop()
	y, err := startProcess(ctx, dir+"/y", "server", "server.url", serverArgs...)
	if err != nil {
		return err
	}
	defer y.stop()
	fleet, err := route(strings.TrimPrefix(x.url, "http://"), strings.TrimPrefix(y.url, "http://"))
	if err != nil {
		return err
	}
	defer fleet.Close()
	check := func(jobs string) error {
		return runFleetCheck([]string{"-revision", buildRevision, "-url", "http://" + fleet.Addr().String(), "-namespace", "phase4", "-pool", "route", "-expect-active-jobs", jobs})
	}
	if err = check("1"); err != nil {
		return err
	}
	roots, err := runnerTLS(dir + "/ca")
	if err != nil {
		return err
	}
	pub, priv, err := ed25519.GenerateKey(nil)
	if err != nil {
		return err
	}
	join, err := os.ReadFile(a.dir + "/join-token")
	if err != nil {
		return err
	}
	bootstrap, err := runner.NewClientWithTLS(addr, nil, "", roots)
	if err != nil {
		return err
	}
	info, err := bootstrap.Enrol(ctx, pub, string(join), "router", buildRevision, "native", nil, nil)
	if err != nil {
		return err
	}
	worker, err := runner.NewClientWithTLS(addr, priv, info.RunnerID, roots)
	if err != nil {
		return err
	}
	job, err := claim(ctx, worker)
	if err != nil {
		return err
	}
	start := time.Now()
	x.stop()
	a.stop()
	beat, err := worker.Heartbeat(ctx, job.ID, job.Token)
	if err != nil {
		return err
	}
	if !beat.Continue {
		return errors.New("lease not renewed through service")
	}
	if err = worker.UploadArtifact(ctx, job.ID, job.Token, "report", strings.NewReader("routed"), 6); err != nil {
		return err
	}
	if err = worker.Result(ctx, job.ID, job.Token, api.Result{Phase: api.PhaseSucceeded, OutputParameters: []api.OutputParameter{{Name: "pairs", Value: "ok"}}}); err != nil {
		return err
	}
	if err = check("0"); err != nil {
		return err
	}
	db, err := sql.Open("postgres", *dsn)
	if err != nil {
		return err
	}
	defer db.Close()
	var completed bool
	if err = db.QueryRowContext(ctx, `SELECT result->>'phase'='Succeeded' FROM runner_broker_jobs WHERE id=$1 AND scope='phase4/route'`, job.ID).Scan(&completed); err != nil {
		return err
	}
	elapsed := time.Since(start)
	if !completed || elapsed > 60*time.Second {
		return errors.New("routed recovery failed")
	}
	fmt.Printf("ROUTED_FAILOVER_SECONDS=%.6f\n", elapsed.Seconds())
	return nil
}
