package sqldb

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	testcontainers "github.com/testcontainers/testcontainers-go"
	testpostgres "github.com/testcontainers/testcontainers-go/modules/postgres"
	"github.com/testcontainers/testcontainers-go/wait"
	"github.com/upper/db/v4"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	"github.com/argoproj/argo-workflows/v4/config"
	wfv1 "github.com/argoproj/argo-workflows/v4/pkg/apis/workflow/v1alpha1"
	sutils "github.com/argoproj/argo-workflows/v4/server/utils"
	"github.com/argoproj/argo-workflows/v4/util/instanceid"
	"github.com/argoproj/argo-workflows/v4/util/logging"
	usqldb "github.com/argoproj/argo-workflows/v4/util/sqldb"
)

func Test_archivedWorkflowMetadata_argumentsUnmarshal(t *testing.T) {
	tests := []struct {
		name          string
		argumentsJSON string
		wantParams    int
		wantFirstName string
	}{
		{
			name:          "empty arguments",
			argumentsJSON: `{}`,
			wantParams:    0,
		},
		{
			name:          "with parameters",
			argumentsJSON: `{"parameters":[{"name":"message","value":"hello world"},{"name":"env","value":"production"}]}`,
			wantParams:    2,
			wantFirstName: "message",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			md := archivedWorkflowMetadata{Arguments: tt.argumentsJSON}
			arguments := wfv1.Arguments{}
			err := json.Unmarshal([]byte(md.Arguments), &arguments)
			require.NoError(t, err)
			assert.Len(t, arguments.Parameters, tt.wantParams)
			if tt.wantParams > 0 {
				assert.Equal(t, tt.wantFirstName, arguments.Parameters[0].Name)
			}
		})
	}
}

func Test_archiveTitleColumnQuery(t *testing.T) {
	for dialect, scope := range map[usqldb.DBType]string{
		usqldb.Postgres: "table_catalog = current_database() and table_schema = current_schema()",
		usqldb.MySQL:    "table_schema = database()",
	} {
		query := archiveTitleColumnQuery(dialect)
		assert.Contains(t, query, "information_schema.columns")
		assert.Contains(t, query, "table_name = '"+archiveTableName+"'")
		assert.Contains(t, query, "column_name = 'title'")
		assert.Contains(t, query, scope)
	}
}

// failingSession is a session whose queries always fail, standing in for an unreachable database.
type failingSession struct {
	db.Session
}

func (failingSession) SQL() db.SQL { return failingSQL{} }

type failingSQL struct {
	db.SQL
}

func (failingSQL) Query(interface{}, ...interface{}) (*sql.Rows, error) {
	return nil, errors.New("database is unreachable")
}

func Test_archiveTitleColumn_use(t *testing.T) {
	ctx := logging.TestContext(t.Context())
	byTitle := sutils.ListOptions{NameTitleContains: "nightly"}

	// A probe that fails is not remembered, so that it is repeated rather than pinning the
	// archive to searching the workflow JSON...
	var column archiveTitleColumn
	assert.False(t, column.use(ctx, failingSession{}, usqldb.Postgres, byTitle))
	assert.False(t, column.known)

	// ...until the database answers, and that answer is final.
	column.remember(true)
	assert.True(t, column.use(ctx, nil, usqldb.Postgres, byTitle))
	column.remember(false)
	assert.False(t, column.use(ctx, nil, usqldb.Postgres, byTitle))

	// Searches that are not by title never need the answer, so they never query the database.
	fresh := archiveTitleColumn{}
	assert.False(t, fresh.use(ctx, nil, usqldb.Postgres, sutils.ListOptions{Name: "workflow"}))
	assert.False(t, fresh.known)
}

func TestMigrateChanges_titleSearch(t *testing.T) {
	for _, dbType := range []usqldb.DBType{usqldb.MySQL, usqldb.Postgres} {
		t.Run(string(dbType), func(t *testing.T) {
			var changes []string
			for _, change := range MigrateChanges("test", "argo_workflows", dbType) {
				switch c := change.(type) {
				case usqldb.AnsiSQLChange:
					changes = append(changes, string(c))
				case usqldb.TypedChange:
					if c.Changes[dbType] != nil {
						changes = append(changes, fmt.Sprint(c.Changes[dbType]))
					}
				}
			}
			// The migration ends with the generated title column, followed by its indexes.
			if dbType == usqldb.MySQL {
				assert.Equal(t, []string{
					`alter table argo_archived_workflows add column title varchar(256) generated always as (left(coalesce(json_unquote(json_extract(workflow, '$.metadata.annotations."workflows.argoproj.io/title"')), ''), 256)) stored`,
					"create index argo_archived_workflows_title_idx on argo_archived_workflows (clustername, instanceid, namespace, title)",
				}, changes[len(changes)-2:])
				return
			}
			assert.Equal(t, "alter table argo_archived_workflows add column if not exists title text generated always as (coalesce(workflow->'metadata'->'annotations'->>'workflows.argoproj.io/title', '')) stored", changes[len(changes)-2])
			assert.Equal(t, "pgTrgmIndexesChange{}", changes[len(changes)-1])
			assert.Len(t, pgTrgmIndexStatements, 3)
			for _, statement := range pgTrgmIndexStatements {
				assert.Contains(t, statement, "using gin (")
				assert.Contains(t, statement, "gin_trgm_ops)")
			}
		})
	}
}

// skipWithoutDocker skips database integration tests when no container runtime is available.
func skipWithoutDocker(t *testing.T) {
	t.Helper()
	if _, err := testcontainers.ProviderDefault.GetProvider(); err != nil {
		t.Skipf("no container runtime available: %v", err)
	}
}

// TestPostgresTitleSearch runs the archive migration against PostgreSQL and checks that title and
// label searches use the generated column and the trigram indexes, and that an archive without the
// column keeps working through the JSON fallback.
func TestPostgresTitleSearch(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("This test uses a Linux container image and therefore cannot be performed on the Windows platform")
	}
	ctx := logging.TestContext(t.Context())
	skipWithoutDocker(t)

	c, err := testpostgres.Run(ctx, "postgres:17.4-alpine",
		testpostgres.WithDatabase("argo"),
		testpostgres.WithUsername("argo"),
		testpostgres.WithPassword("argo"),
		testcontainers.WithWaitStrategy(
			wait.ForLog("database system is ready to accept connections").WithOccurrence(2).WithStartupTimeout(60*time.Second)),
	)
	require.NoError(t, err)
	t.Cleanup(func() {
		if termErr := testcontainers.TerminateContainer(c); termErr != nil {
			t.Logf("failed to terminate container: %s", termErr)
		}
	})
	host, err := c.Host(ctx)
	require.NoError(t, err)
	p, err := c.MappedPort(ctx, "5432/tcp")
	require.NoError(t, err)
	port, err := strconv.Atoi(p.Port())
	require.NoError(t, err)

	proxy, err := usqldb.NewSessionProxy(ctx, usqldb.SessionProxyConfig{
		DBConfig: config.DBConfig{
			PostgreSQL: &config.PostgreSQLConfig{
				DatabaseConfig: config.DatabaseConfig{Database: "argo", Host: host, Port: port},
			},
		},
		Username: "argo",
		Password: "argo",
	})
	require.NoError(t, err)
	t.Cleanup(func() { proxy.Close() })
	require.NoError(t, Migrate(ctx, proxy.Session(ctx), "test", "argo_workflows", proxy.DBType()))
	testPagePersistence(t, proxy)
	sess := proxy.Session(ctx)

	t.Run("TestMigration", func(t *testing.T) {
		rows, err := sess.SQL().Query(`select indexname from pg_indexes where tablename in ('argo_archived_workflows', 'argo_archived_workflows_labels')`)
		require.NoError(t, err)
		defer rows.Close()
		var indexes []string
		for rows.Next() {
			var name string
			require.NoError(t, rows.Scan(&name))
			indexes = append(indexes, name)
		}
		require.NoError(t, rows.Err())
		for _, statement := range pgTrgmIndexStatements {
			name := strings.SplitN(strings.TrimPrefix(statement, "create index if not exists "), " ", 2)[0]
			assert.Contains(t, indexes, name)
		}
	})

	archive := NewWorkflowArchive(proxy, "test", "", instanceid.NewService(""))
	now := metav1.Now()
	for _, wf := range []*wfv1.Workflow{
		{
			ObjectMeta: metav1.ObjectMeta{
				Name:              "nightly-report",
				Namespace:         "default",
				UID:               types.UID("test-uid-001"),
				CreationTimestamp: now,
				Labels:            map[string]string{"env": "test"},
				Annotations:       map[string]string{"workflows.argoproj.io/title": "Nightly 100%_! report"},
			},
			Status: wfv1.WorkflowStatus{Phase: wfv1.WorkflowSucceeded, StartedAt: now, FinishedAt: now},
		},
		{
			ObjectMeta: metav1.ObjectMeta{
				Name:              "other-workflow",
				Namespace:         "default",
				UID:               types.UID("test-uid-002"),
				CreationTimestamp: now,
				Labels:            map[string]string{"env": "production"},
			},
			Status: wfv1.WorkflowStatus{Phase: wfv1.WorkflowSucceeded, StartedAt: now, FinishedAt: now},
		},
	} {
		require.NoError(t, archive.ArchiveWorkflow(ctx, wf))
	}

	t.Run("TestStartupProbe", func(t *testing.T) {
		// The probe at startup found the migrated column, so no query is needed to answer.
		assert.True(t, archive.(*workflowArchive).titleColumn.use(ctx, nil, usqldb.Postgres, sutils.ListOptions{NameTitleContains: "x"}))
	})

	for name, tt := range map[string]struct {
		options sutils.ListOptions
		want    []string
	}{
		"title, case-insensitive":                {sutils.ListOptions{NameTitleContains: "NIGHTLY 100%_! REPORT"}, []string{"nightly-report"}},
		"title, LIKE metacharacters are literal": {sutils.ListOptions{NameTitleContains: "100%_!"}, []string{"nightly-report"}},
		"title, escaped metacharacters":          {sutils.ListOptions{NameTitleContains: "100x_!"}, nil},
		"title, escape character":                {sutils.ListOptions{NameTitleContains: `\`}, nil},
		"name":                                   {sutils.ListOptions{NameTitleContains: "OTHER"}, []string{"other-workflow"}},
		"label, substring":                       {sutils.ListOptions{LabelContains: "V=TES"}, []string{"nightly-report"}},
		"label, LIKE metacharacters":             {sutils.ListOptions{LabelContains: "env=test"}, []string{"nightly-report"}},
		"label, no match":                        {sutils.ListOptions{LabelContains: "env=staging"}, nil},
	} {
		t.Run("TestListWorkflows "+name, func(t *testing.T) {
			options := tt.options
			options.Namespace = "default"
			options.Limit = 10
			results, err := archive.ListWorkflows(ctx, options)
			require.NoError(t, err)
			var names []string
			for _, wf := range results {
				names = append(names, wf.Name)
			}
			assert.ElementsMatch(t, tt.want, names)
			count, err := archive.CountWorkflows(ctx, options)
			require.NoError(t, err)
			assert.EqualValues(t, len(tt.want), count)
			more, err := archive.HasMoreWorkflows(ctx, options.WithLimit(0))
			require.NoError(t, err)
			assert.Equal(t, len(tt.want) > 0, more)
		})
	}

	t.Run("TestTrigramIndexesUsed", func(t *testing.T) {
		// The LIKE predicates the selector generates are served by the trigram indexes. Sequential
		// scans are disabled because the tiny table would otherwise make them cheaper than an index.
		require.NoError(t, sess.TxContext(ctx, func(tx db.Session) error {
			if _, err := tx.SQL().Exec(`set local enable_seqscan = off`); err != nil {
				return err
			}
			for query, index := range map[string]string{
				`explain select uid from argo_archived_workflows where lower(title) like ? escape '!'`:                       "argo_archived_workflows_title_trgm_idx",
				`explain select uid from argo_archived_workflows where lower(name) like ? escape '!'`:                        "argo_archived_workflows_name_trgm_idx",
				`explain select uid from argo_archived_workflows_labels where lower(name || '=' || value) like ? escape '!'`: "argo_archived_workflows_labels_trgm_idx",
			} {
				rows, err := tx.SQL().Query(query, "%nightly%")
				require.NoError(t, err)
				var plan string
				for rows.Next() {
					var line string
					require.NoError(t, rows.Scan(&line))
					plan += line + "\n"
				}
				require.NoError(t, rows.Close())
				assert.Contains(t, plan, index, "plan for %s", query)
			}
			return nil
		}, nil))
	})

	t.Run("TestUnmigratedArchive", func(t *testing.T) {
		// An archive without the title column (for example one migrated by an older controller)
		// falls back to extracting the title from the workflow JSON.
		_, err := sess.SQL().Exec(`alter table argo_archived_workflows drop column title`)
		require.NoError(t, err)
		legacy := NewWorkflowArchive(proxy, "test", "", instanceid.NewService(""))
		results, err := legacy.ListWorkflows(ctx, sutils.ListOptions{Namespace: "default", Limit: 10, NameTitleContains: "NIGHTLY 100%_!"})
		require.NoError(t, err)
		require.Len(t, results, 1)
		assert.Equal(t, "nightly-report", results[0].Name)
	})
}
