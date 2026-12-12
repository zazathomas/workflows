package sqldb

import (
	"context"
	"encoding/json"
	"fmt"
	"hash/fnv"
	"strings"
	"time"

	"github.com/upper/db/v4"

	wfv1 "github.com/argoproj/argo-workflows/v4/pkg/apis/workflow/v1alpha1"
	"github.com/argoproj/argo-workflows/v4/util/env"
	"github.com/argoproj/argo-workflows/v4/util/logging"
	"github.com/argoproj/argo-workflows/v4/util/sqldb"
)

const (
	OffloadNodeStatusDisabled = "Workflow has offloaded nodes, but offloading has been disabled"
	// offloadPageChunkSize bounds the number of (uid, version) pairs in one statement. Two bound
	// parameters per pair stay far below the placeholder limits of PostgreSQL, MySQL and SQLite.
	offloadPageChunkSize = 50
)

type UUIDVersion struct {
	UID     string `db:"uid"`
	Version string `db:"version"`
}

type OffloadNodeStatusRepo interface {
	Save(ctx context.Context, uid, namespace string, nodes wfv1.Nodes) (string, error)
	Get(ctx context.Context, uid, version string) (wfv1.Nodes, error)
	List(ctx context.Context, namespace string) (map[UUIDVersion]wfv1.Nodes, error)
	ListOldOffloads(ctx context.Context, namespace string) (map[string][]string, error)
	Delete(ctx context.Context, uid, version string) error
	IsEnabled() bool
}

// OffloadNodeStatusBulkReader reads exactly the offloaded node status records a page of workflows
// references. It is deliberately separate from OffloadNodeStatusRepo: repositories and their
// generated mocks that predate it keep compiling, and a caller falls back to List when a repository
// does not implement it. The cluster and namespace are matched exactly, so a record cannot be read
// for another cluster or namespace of the same uid and version.
type OffloadNodeStatusBulkReader interface {
	// ListByUIDVersions returns the records of the requested (uid, version) pairs that exist. A pair
	// without a record is absent from the result, not an error, so a caller can keep the workflow and
	// its offload version when the record has expired.
	ListByUIDVersions(ctx context.Context, namespace string, versions []UUIDVersion) (map[UUIDVersion]wfv1.Nodes, error)
}

var _ OffloadNodeStatusBulkReader = (*nodeOffloadRepo)(nil)

func NewOffloadNodeStatusRepo(ctx context.Context, log logging.Logger, sessionProxy *sqldb.SessionProxy, clusterName, tableName string) (OffloadNodeStatusRepo, error) {
	// this environment variable allows you to make Argo Workflows delete offloaded data more or less aggressively,
	// useful for testing
	ttl := env.LookupEnvDurationOr(ctx, "OFFLOAD_NODE_STATUS_TTL", 5*time.Minute)
	log.WithField("ttl", ttl).Debug(ctx, "Node status offloading config")
	return &nodeOffloadRepo{sessionProxy: sessionProxy, clusterName: clusterName, tableName: tableName, ttl: ttl, log: log}, nil
}

type nodesRecord struct {
	ClusterName string `db:"clustername"`
	UUIDVersion
	Namespace string `db:"namespace"`
	Nodes     string `db:"nodes"`
}

type nodeOffloadRepo struct {
	sessionProxy *sqldb.SessionProxy
	clusterName  string
	tableName    string
	// time to live - at what ttl an offload becomes old
	ttl time.Duration
	log logging.Logger
}

func (wdc *nodeOffloadRepo) IsEnabled() bool {
	return true
}

func nodeStatusVersion(s wfv1.Nodes) (string, string, error) {
	marshalled, err := json.Marshal(s)
	if err != nil {
		return "", "", err
	}

	h := fnv.New32()
	_, _ = h.Write(marshalled)
	return string(marshalled), fmt.Sprintf("fnv:%v", h.Sum32()), nil
}

func (wdc *nodeOffloadRepo) Save(ctx context.Context, uid, namespace string, nodes wfv1.Nodes) (string, error) {
	marshalled, version, err := nodeStatusVersion(nodes)
	if err != nil {
		return "", err
	}

	record := &nodesRecord{
		ClusterName: wdc.clusterName,
		UUIDVersion: UUIDVersion{
			UID:     uid,
			Version: version,
		},
		Namespace: namespace,
		Nodes:     marshalled,
	}

	logCtx := wdc.log.WithFields(logging.Fields{"uid": uid, "version": version})
	logCtx.Debug(ctx, "Offloading nodes")
	err = wdc.sessionProxy.With(ctx, func(s db.Session) error {
		_, insertErr := s.Collection(wdc.tableName).Insert(record)
		if insertErr != nil {
			// if we have a duplicate, then it must have the same clustername+uid+version, which MUST mean that we
			// have already written this record
			if !isDuplicateKeyError(insertErr) {
				return insertErr
			}
			logCtx.WithField("err", insertErr).Debug(ctx, "Ignoring duplicate key error")
		}
		return nil
	})
	if err != nil {
		return "", err
	}
	// Don't need to clean up the old records here, we have a scheduled cleanup mechanism.
	// If we clean them up here, when we update, if there is an update conflict, we will not be able to go back.
	return version, nil
}

func isDuplicateKeyError(err error) bool {
	// postgres
	if strings.Contains(err.Error(), "duplicate key") {
		return true
	}
	// mysql
	if strings.Contains(err.Error(), "Duplicate entry") {
		return true
	}
	return false
}

func (wdc *nodeOffloadRepo) Get(ctx context.Context, uid, version string) (wfv1.Nodes, error) {
	wdc.log.WithFields(logging.Fields{"uid": uid, "version": version}).Debug(ctx, "Getting offloaded nodes")
	var nodes wfv1.Nodes
	err := wdc.sessionProxy.With(ctx, func(s db.Session) error {
		r := &nodesRecord{}
		err := s.SQL().
			SelectFrom(wdc.tableName).
			Where(db.Cond{"clustername": wdc.clusterName}).
			And(db.Cond{"uid": uid}).
			And(db.Cond{"version": version}).
			One(r)
		if err != nil {
			return err
		}
		n := &wfv1.Nodes{}
		err = json.Unmarshal([]byte(r.Nodes), n)
		if err != nil {
			return err
		}
		nodes = *n
		return nil
	})
	if err != nil {
		return nil, err
	}
	return nodes, nil
}

// ListByUIDVersions reads the requested pairs in bounded chunks, each statement selecting only
// exact (uid, version) matches within the cluster and namespace.
func (wdc *nodeOffloadRepo) ListByUIDVersions(ctx context.Context, namespace string, versions []UUIDVersion) (map[UUIDVersion]wfv1.Nodes, error) {
	pairs := pageUUIDVersions(versions)
	res := make(map[UUIDVersion]wfv1.Nodes, len(pairs))
	if len(pairs) == 0 {
		return res, nil
	}
	wdc.log.WithFields(logging.Fields{"namespace": namespace, "pairs": len(pairs)}).Debug(ctx, "Listing offloaded nodes for a page")
	err := wdc.sessionProxy.With(ctx, func(s db.Session) error {
		for _, chunk := range chunkUUIDVersions(pairs, offloadPageChunkSize) {
			var records []nodesRecord
			err := s.SQL().
				Select("uid", "version", "nodes").
				From(wdc.tableName).
				Where(db.Cond{"clustername": wdc.clusterName}).
				And(db.Cond{"namespace": namespace}).
				And(offloadPairsCond(chunk)).
				All(&records)
			if err != nil {
				return err
			}
			for _, r := range records {
				nodes := &wfv1.Nodes{}
				if err := json.Unmarshal([]byte(r.Nodes), nodes); err != nil {
					return err
				}
				res[UUIDVersion{UID: r.UID, Version: r.Version}] = *nodes
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return res, nil
}

// pageUUIDVersions returns the distinct, well-formed pairs in first-seen order. Empty uids or
// versions cannot name a record and are dropped rather than matched as empty strings.
func pageUUIDVersions(versions []UUIDVersion) []UUIDVersion {
	seen := make(map[UUIDVersion]struct{}, len(versions))
	pairs := make([]UUIDVersion, 0, len(versions))
	for _, v := range versions {
		if v.UID == "" || v.Version == "" {
			continue
		}
		if _, ok := seen[v]; ok {
			continue
		}
		seen[v] = struct{}{}
		pairs = append(pairs, v)
	}
	return pairs
}

// chunkUUIDVersions splits pairs into chunks of at most size, so a page of any length is read with
// statements of bounded width.
func chunkUUIDVersions(pairs []UUIDVersion, size int) [][]UUIDVersion {
	chunks := make([][]UUIDVersion, 0, (len(pairs)+size-1)/size)
	for len(pairs) > 0 {
		n := min(size, len(pairs))
		chunks = append(chunks, pairs[:n])
		pairs = pairs[n:]
	}
	return chunks
}

// offloadPairsCond matches exactly the (uid, version) pairs of a chunk. Matching both columns of
// each pair rather than one IN list of uids and one of versions keeps another version of a uid out
// of the result, and OR of equality conditions is understood by every supported dialect.
func offloadPairsCond(chunk []UUIDVersion) *db.OrExpr {
	conds := make([]db.LogicalExpr, len(chunk))
	for i, v := range chunk {
		conds[i] = db.Cond{"uid": v.UID, "version": v.Version}
	}
	return db.Or(conds...)
}

func (wdc *nodeOffloadRepo) List(ctx context.Context, namespace string) (map[UUIDVersion]wfv1.Nodes, error) {
	wdc.log.WithFields(logging.Fields{"namespace": namespace}).Debug(ctx, "Listing offloaded nodes")
	var res map[UUIDVersion]wfv1.Nodes
	err := wdc.sessionProxy.With(ctx, func(s db.Session) error {
		var records []nodesRecord
		err := s.SQL().
			Select("uid", "version", "nodes").
			From(wdc.tableName).
			Where(db.Cond{"clustername": wdc.clusterName}).
			And(namespaceEqual(namespace)).
			All(&records)
		if err != nil {
			return err
		}

		res = make(map[UUIDVersion]wfv1.Nodes)
		for _, r := range records {
			nodes := &wfv1.Nodes{}
			err = json.Unmarshal([]byte(r.Nodes), nodes)
			if err != nil {
				return err
			}
			res[UUIDVersion{UID: r.UID, Version: r.Version}] = *nodes
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return res, nil
}

func (wdc *nodeOffloadRepo) ListOldOffloads(ctx context.Context, namespace string) (map[string][]string, error) {
	wdc.log.WithFields(logging.Fields{"namespace": namespace}).Debug(ctx, "Listing old offloaded nodes")
	var x map[string][]string
	err := wdc.sessionProxy.With(ctx, func(s db.Session) error {
		var records []UUIDVersion
		err := s.SQL().
			Select("uid", "version").
			From(wdc.tableName).
			Where(db.Cond{"clustername": wdc.clusterName}).
			And(namespaceEqual(namespace)).
			And(wdc.oldOffload()).
			All(&records)
		if err != nil {
			return err
		}
		x = make(map[string][]string)
		for _, r := range records {
			x[r.UID] = append(x[r.UID], r.Version)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return x, nil
}

func (wdc *nodeOffloadRepo) Delete(ctx context.Context, uid, version string) error {
	if uid == "" {
		return fmt.Errorf("invalid uid")
	}
	if version == "" {
		return fmt.Errorf("invalid version")
	}
	logCtx := wdc.log.WithFields(logging.Fields{"uid": uid, "version": version})
	logCtx.Debug(ctx, "Deleting offloaded nodes")
	return wdc.sessionProxy.With(ctx, func(s db.Session) error {
		rs, err := s.SQL().
			DeleteFrom(wdc.tableName).
			Where(db.Cond{"clustername": wdc.clusterName}).
			And(db.Cond{"uid": uid}).
			And(db.Cond{"version": version}).
			Exec()
		if err != nil {
			return err
		}
		rowsAffected, err := rs.RowsAffected()
		if err != nil {
			return err
		}
		logCtx.WithField("rowsAffected", rowsAffected).Debug(ctx, "Deleted offloaded nodes")
		return nil
	})
}

func (wdc *nodeOffloadRepo) oldOffload() string {
	return fmt.Sprintf("updatedat < current_timestamp - interval '%d' second", int(wdc.ttl.Seconds()))
}
