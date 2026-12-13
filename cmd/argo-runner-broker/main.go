package main

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"os/signal"
	"path"
	"strconv"
	"strings"
	"syscall"
	"time"

	"k8s.io/apimachinery/pkg/util/validation"

	"github.com/argoproj/argo-workflows/v4/pkg/runner/api"
	"github.com/argoproj/argo-workflows/v4/runner/broker"
)

const usage = "usage: argo-runner-broker serve | issuer CONFIG | plugin | migrate | mint TTL | tokens list | revoke-token TOKEN_ID | delete-worker REVOKED_ID | drain RUNNER_ID | revoke RUNNER_ID | " +
	"credential list [--json] | credential set NAME (--from-env FILE | --entry KEY=VALUE)... [--allow-service-account SA]... [--allow-template NAME]... | " +
	"credential import FILE [--name NAME] | credential delete NAME | credential rekey | credential keygen | " +
	"audit [--json] [--attempts] [--job JOB] [--operation OP] [--outcome OUTCOME] [--limit N] [--before SEQ]"

const credentialUsage = "usage: argo-runner-broker credential list [--json] | set NAME (--from-env FILE | --entry KEY=VALUE)... " +
	"[--allow-service-account SA]... [--allow-template NAME]... | import FILE [--name NAME] | delete NAME | rekey | keygen"

const (
	// credentialKeyBytes is the AES-256 key length of every key in the broker's credential keyring.
	credentialKeyBytes = 32
	// maxCredentialName is the longest credential name: a DNS label, as the broker requires.
	maxCredentialName = 32
)

func main() {
	log.SetFlags(0)
	if err := run(); err != nil {
		log.Fatal(err)
	}
}

func run() error {
	if len(os.Args) < 2 {
		return errors.New(usage)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	mode := os.Args[1]
	if mode == "issuer" {
		if len(os.Args) != 3 {
			return errors.New(usage)
		}
		return runIssuer(ctx, os.Args[2])
	}
	sub := ""
	if len(os.Args) > 2 {
		sub = os.Args[2]
	}
	namespace, pool := os.Getenv("BROKER_NAMESPACE"), os.Getenv("BROKER_POOL")
	credentials := mode == "credential"
	// keygen needs nothing but a source of randomness: no database, key or plugin token.
	keygen := credentials && sub == "keygen"
	if !keygen {
		switch mode {
		case "mint", "tokens", "drain", "revoke", "delete-worker", "revoke-token", "credential", "audit":
			return runAdmin(ctx, mode, os.Args[2:], os.Stdout)
		}
	}
	var pluginErr error
	var token, adminToken string
	if mode == "plugin" || mode == "serve" {
		raw, err := os.ReadFile(os.Getenv("BROKER_PLUGIN_TOKEN_FILE"))
		if mode == "plugin" && os.Getenv("BROKER_PLUGIN_TOKEN_FILE") == "" {
			token = strings.TrimSpace(os.Getenv("BROKER_PLUGIN_TOKEN"))
		} else if err != nil {
			if mode != "plugin" {
				return errors.New("could not read BROKER_PLUGIN_TOKEN_FILE")
			}
			pluginErr = errors.New("could not read BROKER_PLUGIN_TOKEN_FILE")
		} else {
			token = strings.TrimSpace(string(raw))
		}
	}
	if mode == "serve" && os.Getenv("BROKER_ADMIN_TOKENS_FILE") == "" {
		// BROKER_ADMIN_TOKENS_FILE, a list of scoped tokens the broker reloads
		// on SIGHUP, replaces the single all-powerful token.
		if path := os.Getenv("BROKER_ADMIN_TOKEN_FILE"); path != "" {
			raw, err := os.ReadFile(path)
			if err != nil {
				return errors.New("could not read BROKER_ADMIN_TOKEN_FILE")
			}
			adminToken = strings.TrimSpace(string(raw))
		} else if val := strings.TrimSpace(os.Getenv("BROKER_ADMIN_TOKEN")); val != "" {
			adminToken = val
		}
	}
	if keygen {
		key := make([]byte, credentialKeyBytes)
		if _, err := rand.Read(key); err != nil {
			return errors.New("could not generate a credential key")
		}
		fmt.Println(base64.StdEncoding.EncodeToString(key))
		return nil
	}
	var keys *broker.Keyring
	var kms broker.KeyWrapper
	var identity *broker.IdentityConfig
	var identityKeyFile string
	if mode == "serve" {
		var err error
		if keys, err = loadKeyring(); err != nil {
			return err
		}
		if kms, err = broker.NewKeyWrapper(ctx, os.Getenv("BROKER_CREDENTIAL_KMS")); err != nil {
			return err
		}
		if identity, identityKeyFile, err = identityConfigFromEnv(); err != nil {
			return err
		}
	}
	if mode == "plugin" {
		p := broker.NewPluginEndpoint(os.Getenv("BROKER_URL"), token, "/var/run/argo/token", namespace, pool, pluginErr)
		return serve(ctx, "127.0.0.1:10176", p, "", "")
	}
	if mode != "serve" && mode != "migrate" {
		return errors.New("unknown broker command")
	}
	dsn := os.Getenv("BROKER_DATABASE_URL")
	if dsn == "" {
		return errors.New("BROKER_DATABASE_URL is required")
	}
	db, err := sql.Open("postgres", dsn)
	if err != nil {
		return errors.New("invalid broker database configuration")
	}
	defer func() { _ = db.Close() }()
	maxOpenConns := 32
	if value := os.Getenv("BROKER_DB_MAX_OPEN_CONNS"); value != "" {
		maxOpenConns, err = strconv.Atoi(value)
		if err != nil || maxOpenConns < 1 || maxOpenConns > 512 {
			return errors.New("invalid BROKER_DB_MAX_OPEN_CONNS: must be between 1 and 512")
		}
	}
	db.SetMaxOpenConns(maxOpenConns)
	db.SetMaxIdleConns(max(maxOpenConns/2, 8))
	db.SetConnMaxLifetime(30 * time.Minute)
	startup, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	if err = db.PingContext(startup); err != nil {
		return errors.New("could not connect to broker database")
	}
	if mode == "migrate" {
		if err = broker.Migrate(startup, db); err != nil {
			return errors.New("broker schema migration failed")
		}
		return nil
	}
	limit := 8
	if value := os.Getenv("BROKER_CONCURRENCY"); value != "" {
		limit, err = strconv.Atoi(value)
		if err != nil {
			return errors.New("invalid BROKER_CONCURRENCY")
		}
	}
	// A controller upgrade or leader election longer than the interest window
	// fails every running remote step, so it is an operator decision.
	interest := 0
	if value := os.Getenv("BROKER_INTEREST_SECONDS"); value != "" {
		interest, err = strconv.Atoi(value)
		if err != nil || interest <= 0 {
			return errors.New("invalid BROKER_INTEREST_SECONDS: must be a positive number of seconds")
		}
	}
	maxQueued := 0
	if value := os.Getenv("BROKER_MAX_QUEUED"); value != "" {
		maxQueued, err = strconv.Atoi(value)
		if err != nil || maxQueued <= 0 {
			return errors.New("invalid BROKER_MAX_QUEUED: must be a positive integer")
		}
	}
	maxClaimWaiters := 0
	if value := os.Getenv("BROKER_MAX_CLAIM_WAITERS"); value != "" {
		maxClaimWaiters, err = strconv.Atoi(value)
		if err != nil || maxClaimWaiters <= 0 {
			return errors.New("invalid BROKER_MAX_CLAIM_WAITERS: must be a positive integer")
		}
	}
	retentionHours := 0
	if value := os.Getenv("BROKER_RETENTION_HOURS"); value != "" {
		retentionHours, err = strconv.Atoi(value)
		if err != nil || retentionHours < 0 {
			return errors.New("invalid BROKER_RETENTION_HOURS: must be a non-negative integer")
		}
	}
	// Audit retention defaults to 30 days and is independent of the finished-job
	// retention: events and attempt history outlive the jobs and logs they describe.
	auditRetentionDays := broker.DefaultAuditRetentionDays
	if value := os.Getenv("BROKER_AUDIT_RETENTION_DAYS"); value != "" {
		auditRetentionDays, err = strconv.Atoi(value)
		if err != nil || auditRetentionDays < 1 {
			return errors.New("invalid BROKER_AUDIT_RETENTION_DAYS: must be a positive integer")
		}
	}
	var admin *broker.AdminAuthorizer
	if mode == "serve" {
		if admin, err = broker.NewAdminAuthorizer(broker.AdminConfig{TokensFile: os.Getenv("BROKER_ADMIN_TOKENS_FILE"), Token: adminToken}); err != nil {
			return err
		}
	}
	b, err := broker.NewServer(db, broker.Config{
		Namespace:          namespace,
		Pool:               pool,
		PluginToken:        token,
		Admin:              admin,
		Concurrency:        limit,
		InterestSeconds:    interest,
		MaxQueued:          maxQueued,
		MaxClaimWaiters:    maxClaimWaiters,
		RetentionHours:     retentionHours,
		AuditRetentionDays: auditRetentionDays,
		CredentialKeys:     keys,
		CredentialKMS:      kms,
		Identity:           identity,
	})
	if err != nil {
		return err
	}
	cert, key := os.Getenv("BROKER_TLS_CERT"), os.Getenv("BROKER_TLS_KEY")
	if cert == "" || key == "" {
		return errors.New("BROKER_TLS_CERT and BROKER_TLS_KEY are required")
	}
	if err := b.Maintain(startup); err != nil {
		return errors.New("broker schema is not usable; run migrate first")
	}
	b.StartNotifier(ctx, dsn)
	// SIGHUP re-reads the admin tokens file and the keyring file, so tokens
	// and keys rotate without a restart; the handler also keeps the default
	// action (termination) from applying to a stray signal.
	hup := make(chan os.Signal, 1)
	signal.Notify(hup, syscall.SIGHUP)
	defer signal.Stop(hup)
	refresh := reloader{broker: b, admin: admin, keyFile: os.Getenv("BROKER_CREDENTIAL_KEY_FILE"), identityKeyFile: identityKeyFile}
	go func() {
		for {
			select {
			case <-ctx.Done():
				return
			case <-hup:
				if err := refresh.reload(ctx); err != nil {
					log.Printf("broker reload: %v", err)
				}
			}
		}
	}()
	go func() {
		ticker := time.NewTicker(30 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				maintenance, done := context.WithTimeout(ctx, 10*time.Second)
				if err := b.Maintain(maintenance); err != nil {
					log.Print("broker maintenance failed")
				}
				done()
			}
		}
	}()
	return serve(ctx, ":8443", b, cert, key)
}

// reloader re-reads the broker's reloadable configuration on SIGHUP.
type reloader struct {
	broker  *broker.Server
	admin   *broker.AdminAuthorizer
	keyFile string
	// identityKeyFile is set only when this broker verifies submissions; its
	// keys rotate under the same signal, keeping the old key until the issuer
	// has switched.
	identityKeyFile string
}

// reload re-reads the admin tokens file, the credential keyring file and,
// when verification is enabled, the pinned issuer keys. Each keeps its last
// good content when the new one is invalid, and the errors say why without a
// token, a credential key or an assertion key. A credential keyring reload is
// also recorded as an audit event, which names the keyring's current key and
// never key material.
func (r reloader) reload(ctx context.Context) error {
	var errs []error
	if r.admin != nil {
		if err := r.admin.Reload(); err != nil {
			errs = append(errs, fmt.Errorf("admin tokens unchanged: %w", err))
		}
	}
	if r.keyFile != "" {
		raw, err := os.ReadFile(r.keyFile)
		if err != nil {
			errs = append(errs, errors.New("credential keys unchanged: could not read BROKER_CREDENTIAL_KEY_FILE"))
			errs = append(errs, r.auditKeyReload(ctx, "", err))
		} else if keys, parseErr := broker.ParseKeyring(string(raw)); parseErr != nil {
			errs = append(errs, fmt.Errorf("credential keys unchanged: %w", parseErr))
			errs = append(errs, r.auditKeyReload(ctx, "", parseErr))
		} else if reloadErr := r.broker.ReloadCredentialKeys(keys); reloadErr != nil {
			errs = append(errs, fmt.Errorf("credential keys unchanged: %w", reloadErr))
			errs = append(errs, r.auditKeyReload(ctx, "", reloadErr))
		} else {
			errs = append(errs, r.auditKeyReload(ctx, keys.CurrentID(), nil))
		}
	}
	if r.identityKeyFile != "" {
		if keys, err := readIdentityKeys(r.identityKeyFile); err != nil {
			errs = append(errs, fmt.Errorf("identity keys unchanged: %w", err))
		} else if err := r.broker.ReloadIdentityKeys(keys); err != nil {
			errs = append(errs, fmt.Errorf("identity keys unchanged: %w", err))
		}
	}
	return errors.Join(errs...)
}

// auditKeyReload records one keyring reload. Its failure is reported beside
// the reload's own result, never instead of it, and names no key.
func (r reloader) auditKeyReload(ctx context.Context, currentKey string, reloadErr error) error {
	if err := r.broker.RecordKeyReload(ctx, currentKey, reloadErr); err != nil {
		return fmt.Errorf("credential key reload was not recorded: %w", err)
	}
	return nil
}

// loadKeyring returns the keys the broker encrypts credentials with, or nil
// when none is configured and the credential features stay disabled.
// BROKER_CREDENTIAL_KEY_FILE takes precedence over BROKER_CREDENTIAL_KEY and
// may hold a multi-key keyring (see broker.ParseKeyring); a single key is
// the legacy format. Keys are never logged and never appear in an error.
func loadKeyring() (*broker.Keyring, error) {
	if path := os.Getenv("BROKER_CREDENTIAL_KEY_FILE"); path != "" {
		raw, err := os.ReadFile(path)
		if err != nil {
			return nil, errors.New("could not read BROKER_CREDENTIAL_KEY_FILE")
		}
		return broker.ParseKeyring(string(raw))
	}
	if key := os.Getenv("BROKER_CREDENTIAL_KEY"); key != "" {
		return broker.ParseKeyring(key)
	}
	return nil, nil
}

// credentialFlags lists the flags each credential subcommand accepts. Every
// flag takes a value except --json.
var credentialFlags = map[string][]string{
	"list":   {"json"},
	"set":    {"from-env", "entry", "allow-service-account", "allow-template"},
	"import": {"from-env", "entry", "name", "allow-service-account", "allow-template"},
	"delete": {},
	"rekey":  {},
}

// runCredential sends validated requests to the broker's scoped admin API.
func runCredential(ctx context.Context, c *adminClient, args []string, out io.Writer) error {
	if len(args) == 0 {
		return errors.New(credentialUsage)
	}
	sub, rest := args[0], args[1:]
	if _, ok := credentialFlags[sub]; !ok {
		return errors.New(credentialUsage)
	}
	positional, flags, err := parseFlags(rest, credentialFlags[sub])
	if err != nil {
		return err
	}
	switch sub {
	case "list":
		if len(positional) != 0 {
			return errors.New("list takes no arguments")
		}
		var list broker.CredentialList
		if err := c.call(ctx, "GET", "credentials", nil, &list); err != nil {
			return err
		}
		if flags["json"] != nil {
			return json.NewEncoder(out).Encode(list.Credentials)
		}
		fmt.Fprintln(out, "NAME\tVERSION\tKEYS\tUPDATED\tUPDATED_BY\tSERVICE_ACCOUNTS\tTEMPLATES")
		for _, c := range list.Credentials {
			writeCredential(out, c)
		}
		return nil
	case "set", "import":
		put, err := parseCredentialPut(sub, positional, flags)
		if err != nil {
			return err
		}
		var meta broker.CredentialMetadata
		if err := c.call(ctx, "PUT", "credentials/"+put.name, put.req, &meta); err != nil {
			return err
		}
		fmt.Fprintf(out, "stored %s version %d (keys: %s)\n", meta.Name, meta.Version, strings.Join(meta.Keys, ", "))
		return nil
	case "delete":
		if len(positional) != 1 {
			return errors.New("delete requires a credential name")
		}
		if err := validateCredentialName(positional[0]); err != nil {
			return err
		}
		if err := c.call(ctx, "DELETE", "credentials/"+positional[0], nil, nil); err != nil {
			return err
		}
		fmt.Fprintf(out, "deleted %s\n", positional[0])
		return nil
	case "rekey":
		if len(positional) != 0 {
			return errors.New("rekey takes no arguments")
		}
		// Credentials are re-sealed under the keyring's current key (or the
		// KMS), in batches while the broker keeps serving. The broker must
		// know that key: send it SIGHUP if it started before the keyring changed.
		var moved int
		if err := c.call(ctx, "POST", "rekey", nil, &moved); err != nil {
			return fmt.Errorf("could not re-encrypt credentials: %w", err)
		}
		fmt.Fprintf(out, "re-encrypted %d credentials\n", moved)
		fmt.Fprintln(out, "keys no longer named by any credential can be removed from the keyring")
		return nil
	}
	return errors.New(credentialUsage)
}

// credentialPut is a parsed `credential set` or `credential import`.
type credentialPut struct {
	name string
	req  broker.PutCredentialRequest
}

// parseCredentialPut validates the name and assembles the entries of a
// `credential set` or `credential import` command. `import FILE` is `set` with
// --from-env FILE; its name defaults to the file's basename without the
// extension and is validated like any other name.
func parseCredentialPut(sub string, positional []string, flags map[string][]string) (*credentialPut, error) {
	fromEnv := flags["from-env"]
	var name string
	switch {
	case sub == "set":
		if len(positional) != 1 {
			return nil, errors.New("set requires a credential name")
		}
		name = positional[0]
	case len(positional) != 1:
		return nil, errors.New("import requires a .env file")
	case len(flags["name"]) > 1:
		return nil, errors.New("import accepts a single --name")
	default:
		fromEnv = append([]string{positional[0]}, fromEnv...)
		if len(flags["name"]) == 1 {
			name = flags["name"][0]
		} else {
			name = strings.TrimSuffix(path.Base(positional[0]), path.Ext(positional[0]))
		}
	}
	if err := validateCredentialName(name); err != nil {
		return nil, err
	}
	// The allowlists restrict which workflows may request the credential; the
	// broker validates their entries.
	req := broker.PutCredentialRequest{AllowedServiceAccounts: flags["allow-service-account"], AllowedTemplates: flags["allow-template"]}
	if len(fromEnv) == 0 && len(flags["entry"]) == 0 {
		return nil, errors.New(sub + " requires --from-env FILE or --entry KEY=VALUE")
	}
	entries, err := credentialEntries(fromEnv, flags["entry"])
	if err != nil {
		return nil, err
	}
	if len(entries) > api.MaxEnvVars {
		return nil, fmt.Errorf("a credential defines at most %d entries, got %d", api.MaxEnvVars, len(entries))
	}
	req.Entries = entries
	return &credentialPut{name: name, req: req}, nil
}

// credentialEntries merges the .env files (in order) with the --entry values
// into the entries of one credential. A variable defined again replaces the
// earlier value and keeps its position. (.env files are also the input of
// `credential import`, the migration path for the runner's removed policy
// field.)
func credentialEntries(fromEnv, entries []string) ([]api.EnvVar, error) {
	var order []string
	values := map[string]string{}
	define := func(name, value string) {
		if _, seen := values[name]; !seen {
			order = append(order, name)
		}
		values[name] = value
	}
	for _, file := range fromEnv {
		f, err := os.Open(file)
		if err != nil {
			return nil, errors.New("could not read --from-env file " + file)
		}
		parsed, err := api.ParseEnvFile(f)
		_ = f.Close()
		if err != nil {
			// ParseEnvFile errors name the line, never a value; keep it that way.
			return nil, fmt.Errorf("%s: %w", file, err)
		}
		for _, e := range parsed {
			define(e.Name, e.Value)
		}
	}
	for _, raw := range entries {
		name, value, ok := strings.Cut(raw, "=")
		// A malformed --entry is never echoed: without "=" the whole text may be the secret.
		if !ok {
			return nil, errors.New("--entry must be KEY=VALUE")
		}
		if !api.ValidEnvVarName(name) {
			return nil, fmt.Errorf("--entry has an invalid variable name %q", name)
		}
		define(name, value)
	}
	list := make([]api.EnvVar, 0, len(order))
	for _, name := range order {
		list = append(list, api.EnvVar{Name: name, Value: values[name]})
	}
	return list, nil
}

// validateCredentialName applies the broker's rule for credential names.
func validateCredentialName(name string) error {
	if len(name) > maxCredentialName || len(validation.IsDNS1123Label(name)) != 0 {
		return fmt.Errorf("credential name %q must be a DNS label of at most %d characters", name, maxCredentialName)
	}
	return nil
}

// parseFlags splits args into positional arguments and repeatable --flags.
// A flag takes the next argument or the text after `=`; --json takes no
// value. Unknown flags and flags without a value are errors.
func parseFlags(args []string, allowed []string) ([]string, map[string][]string, error) {
	permitted := map[string]bool{}
	for _, f := range allowed {
		permitted["--"+f] = true
	}
	positional := []string{}
	flags := map[string][]string{}
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if !strings.HasPrefix(arg, "--") {
			positional = append(positional, arg)
			continue
		}
		name, value, inline := strings.Cut(arg, "=")
		if !permitted[name] {
			return nil, nil, fmt.Errorf("unknown flag %s", name)
		}
		if name == "--json" {
			if inline {
				return nil, nil, errors.New("--json takes no value")
			}
			flags["json"] = []string{""}
			continue
		}
		if !inline {
			i++
			if i >= len(args) {
				return nil, nil, fmt.Errorf("%s requires a value", name)
			}
			value = args[i]
		}
		name = strings.TrimPrefix(name, "--")
		flags[name] = append(flags[name], value)
	}
	return positional, flags, nil
}

// credentialActor records who ran the command as the credential's last
// writer. The broker trims and bounds it.
func credentialActor() string {
	return os.Getenv("USER")
}

func writeCredential(out io.Writer, c broker.CredentialMetadata) {
	fmt.Fprintf(out, "%s\t%d\t%s\t%s\t%s\t%s\t%s\n", c.Name, c.Version, strings.Join(c.Keys, ","), c.UpdatedAt.UTC().Format(time.RFC3339), c.UpdatedBy, strings.Join(c.AllowedServiceAccounts, ","), strings.Join(c.AllowedTemplates, ","))
}

func serve(ctx context.Context, address string, handler http.Handler, cert, key string) error {
	server := &http.Server{Addr: address, Handler: handler, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 10 * time.Second, WriteTimeout: 18 * time.Second, IdleTimeout: 60 * time.Second, MaxHeaderBytes: 16 << 10}
	done := make(chan struct{})
	defer close(done)
	go func() {
		select {
		case <-done:
			return
		case <-ctx.Done():
		}
		shutdown, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		_ = server.Shutdown(shutdown)
	}()
	var err error
	if cert != "" {
		err = server.ListenAndServeTLS(cert, key)
	} else {
		err = server.ListenAndServe()
	}
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}
