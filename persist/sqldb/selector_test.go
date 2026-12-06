package sqldb

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/upper/db/v4"

	"github.com/argoproj/argo-workflows/v4/server/utils"
	"github.com/argoproj/argo-workflows/v4/util/sqldb"
)

// titleJSONExpressions are the expressions that extract the title from the workflow JSON, used by
// archive databases that have no title column.
var titleJSONExpressions = map[sqldb.DBType]string{
	sqldb.Postgres: "(workflow->'metadata'->'annotations'->>'workflows.argoproj.io/title')",
	sqldb.MySQL:    `JSON_UNQUOTE(json_extract(workflow, '$.metadata.annotations."workflows.argoproj.io/title"'))`,
	sqldb.SQLite:   `json_extract(workflow, '$.metadata.annotations."workflows.argoproj.io/title"')`,
}

// labelPairs are the expressions that concatenate a label's name and value.
var labelPairs = map[sqldb.DBType]string{
	sqldb.Postgres: "labels.name || '=' || labels.value",
	sqldb.MySQL:    "concat(labels.name, '=', labels.value)",
	sqldb.SQLite:   "labels.name || '=' || labels.value",
}

const (
	testTable      = "argo_workflows"
	testLabelTable = "argo_workflows_labels"
)

func Test_escapeLike(t *testing.T) {
	assert.Equal(t, "100!%!_!!", escapeLike("100%_!"))
	assert.Equal(t, "nightly report", escapeLike("NiGhTlY REPORT"))
	assert.Equal(t, "", escapeLike(""))
}

func Test_runSubstringClauses(t *testing.T) {
	for _, dialect := range []sqldb.DBType{sqldb.Postgres, sqldb.MySQL, sqldb.SQLite} {
		t.Run(string(dialect), func(t *testing.T) {
			// LIKE metacharacters in the search term are escaped, and the term is wrapped for a
			// substring match.
			escapedTitle := "%100!%!_!!%"
			escapedLabel := "%env=te%"
			// MySQL has no trigram index, so labels are matched by prefix.
			if dialect == sqldb.MySQL {
				escapedLabel = "env=te%"
			}
			labelClause := "exists (select 1 from " + testLabelTable + " as labels where labels.uid = " + testTable + ".uid and lower(" + labelPairs[dialect] + ") like ? escape '!')"

			for _, tt := range []struct {
				name           string
				options        utils.ListOptions
				useTitleColumn bool
				wantClauses    []string
				wantArgs       []any
			}{
				{
					name:           "title from the title column",
					options:        utils.ListOptions{NameTitleContains: "100%_!"},
					useTitleColumn: true,
					wantClauses:    []string{"(lower(name) like ? escape '!' or lower(title) like ? escape '!')"},
					wantArgs:       []any{escapedTitle, escapedTitle},
				},
				{
					name:           "search term is lower-cased",
					options:        utils.ListOptions{NameTitleContains: "NiGhTlY"},
					useTitleColumn: true,
					wantClauses:    []string{"(lower(name) like ? escape '!' or lower(title) like ? escape '!')"},
					wantArgs:       []any{"%nightly%", "%nightly%"},
				},
				{
					name:           "title from the workflow JSON when the column is missing",
					options:        utils.ListOptions{NameTitleContains: "100%_!"},
					useTitleColumn: false,
					wantClauses:    []string{"(lower(name) like ? escape '!' or lower(" + titleJSONExpressions[dialect] + ") like ? escape '!')"},
					wantArgs:       []any{escapedTitle, escapedTitle},
				},
				{
					name:           "labels",
					options:        utils.ListOptions{LabelContains: "ENV=te"},
					useTitleColumn: true,
					wantClauses:    []string{labelClause},
					wantArgs:       []any{escapedLabel},
				},
				{
					name:           "title and labels",
					options:        utils.ListOptions{NameTitleContains: "Nightly", LabelContains: "ENV=te"},
					useTitleColumn: true,
					wantClauses:    []string{"(lower(name) like ? escape '!' or lower(title) like ? escape '!')", labelClause},
					wantArgs:       []any{"%nightly%", "%nightly%", escapedLabel},
				},
				{
					name:           "no substring search",
					options:        utils.ListOptions{Name: "workflow"},
					useTitleColumn: true,
				},
			} {
				t.Run(tt.name, func(t *testing.T) {
					clauses := runSubstringClauses(dialect, testTable, testLabelTable, tt.options, tt.useTitleColumn)
					var gotClauses []string
					var gotArgs []any
					for _, clause := range clauses {
						gotClauses = append(gotClauses, clause.Raw())
						gotArgs = append(gotArgs, clause.Arguments()...)
					}
					assert.Equal(t, tt.wantClauses, gotClauses)
					assert.Equal(t, tt.wantArgs, gotArgs)
				})
			}
		})
	}
}

func Test_BuildWorkflowSelector(t *testing.T) {
	options := utils.ListOptions{NameTitleContains: "100%_!", LabelContains: "env", Limit: 10}

	t.Run("with title column", func(t *testing.T) {
		query, args, err := BuildWorkflowSelector("select workflow from "+testTable+" where instanceid = ?", []any{"instance"}, testTable, testLabelTable, sqldb.SQLite, options, false, true)
		require.NoError(t, err)
		assert.Contains(t, query, "(lower(name) like ? escape '!' or lower(title) like ? escape '!')")
		assert.Contains(t, query, "lower(labels.name || '=' || labels.value) like ? escape '!'")
		assert.NotContains(t, query, "json_extract")
		assert.Equal(t, []any{"instance", "%100!%!_!!%", "%100!%!_!!%", "%env%", 10, 0}, args)
	})

	t.Run("without title column", func(t *testing.T) {
		query, args, err := BuildWorkflowSelector("select workflow from "+testTable+" where instanceid = ?", []any{"instance"}, testTable, testLabelTable, sqldb.SQLite, options, false, false)
		require.NoError(t, err)
		assert.Contains(t, query, "(lower(name) like ? escape '!' or lower("+titleJSONExpressions[sqldb.SQLite]+") like ? escape '!')")
		assert.Equal(t, []any{"instance", "%100!%!_!!%", "%100!%!_!!%", "%env%", 10, 0}, args)
	})
}

// recordingSelector records the raw conditions it is given so that the archived workflow selector can
// be built without a database; any other method panics.
type recordingSelector struct {
	db.Selector
	clauses []string
	args    []any
}

func (s *recordingSelector) And(conds ...interface{}) db.Selector {
	for _, cond := range conds {
		if raw, ok := cond.(*db.RawExpr); ok {
			s.clauses = append(s.clauses, raw.Raw())
			s.args = append(s.args, raw.Arguments()...)
		}
	}
	return s
}

func (s *recordingSelector) Limit(int) db.Selector              { return s }
func (s *recordingSelector) Offset(int) db.Selector             { return s }
func (s *recordingSelector) OrderBy(...interface{}) db.Selector { return s }

func Test_BuildArchivedWorkflowSelector(t *testing.T) {
	for _, dialect := range []sqldb.DBType{sqldb.Postgres, sqldb.MySQL} {
		t.Run(string(dialect), func(t *testing.T) {
			escapedLabel := "%env=te%"
			if dialect == sqldb.MySQL {
				escapedLabel = "env=te%"
			}
			for _, useTitleColumn := range []bool{true, false} {
				title := "title"
				if !useTitleColumn {
					title = titleJSONExpressions[dialect]
				}
				selector, err := BuildArchivedWorkflowSelector(&recordingSelector{}, archiveTableName, archiveLabelsTableName, dialect, utils.ListOptions{Namespace: "default", NameTitleContains: "100%_!", LabelContains: "env=te"}, false, useTitleColumn)
				require.NoError(t, err)

				recording := selector.(*recordingSelector)
				assert.Equal(t, []string{
					"(lower(name) like ? escape '!' or lower(" + title + ") like ? escape '!')",
					"exists (select 1 from " + archiveLabelsTableName + " as labels where labels.uid = " + archiveTableName + ".uid and lower(" + labelPairs[dialect] + ") like ? escape '!')",
				}, recording.clauses)
				assert.Equal(t, []any{"%100!%!_!!%", "%100!%!_!!%", escapedLabel}, recording.args)
			}
		})
	}
}
