package e2e

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/netip"
	"strings"
	"time"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/types"

	ptahv1alpha1 "github.com/stokaro/ptah-operator/api/v1alpha1"
)

type operationSQLClient struct {
	jobUID, podUID, operation string
	resourceUID               string
}

type operationSQLLifetime struct {
	created, endedBefore time.Time
}

// Pod addresses can be reused after a terminal Pod is removed. Keep the API
// creation boundary and the actual container termination boundary beside the
// retained UID. Kubernetes container timestamps have whole-second precision;
// the exclusive upper bound covers that last second, not another polling cycle.
func operationSQLLifetimes(clients map[string]operationSQLClient, pods map[types.UID]corev1.Pod) (map[string]operationSQLLifetime, error) {
	if len(clients) == 0 {
		return nil, errors.New("SQL lifetimes need identified clients")
	}
	lifetimes := make(map[string]operationSQLLifetime, len(clients))
	for host, actor := range clients {
		pod, found := pods[types.UID(actor.podUID)]
		address, err := netip.ParseAddr(pod.Status.PodIP)
		if !found || actor.podUID == "" || pod.UID != types.UID(actor.podUID) || err != nil || address.Unmap().String() != host ||
			pod.CreationTimestamp.IsZero() || !terminalPodLogsComplete(&pod) {
			return nil, errors.New("SQL lifetime lost its exact terminal Pod identity or creation time")
		}
		var finished time.Time
		for _, statuses := range [][]corev1.ContainerStatus{pod.Status.InitContainerStatuses, pod.Status.ContainerStatuses} {
			for _, status := range statuses {
				if status.RestartCount != 0 || status.LastTerminationState.Terminated != nil || status.State.Running != nil {
					return nil, errors.New("SQL lifetime contains a running or restarted container")
				}
				if terminated := status.State.Terminated; terminated != nil {
					if terminated.FinishedAt.IsZero() || terminated.StartedAt.IsZero() || terminated.FinishedAt.Before(&terminated.StartedAt) ||
						terminated.StartedAt.Before(&pod.CreationTimestamp) {
						return nil, fmt.Errorf("SQL lifetime contains incomplete or reversed container dates: podUID=%s resourceVersion=%s container=%s created=%s started=%s finished=%s",
							pod.UID, pod.ResourceVersion, status.Name, pod.CreationTimestamp.UTC().Format(time.RFC3339Nano),
							terminated.StartedAt.UTC().Format(time.RFC3339Nano), terminated.FinishedAt.UTC().Format(time.RFC3339Nano))
					}
					if terminated.FinishedAt.After(finished) {
						finished = terminated.FinishedAt.Time
					}
				}
			}
		}
		if finished.IsZero() || finished.Before(pod.CreationTimestamp.Time) || len(pod.Status.EphemeralContainerStatuses) != 0 {
			return nil, errors.New("SQL lifetime has no complete terminal boundary")
		}
		lifetimes[host] = operationSQLLifetime{created: pod.CreationTimestamp.Time, endedBefore: finished.Truncate(time.Second).Add(time.Second)}
	}
	return lifetimes, nil
}

// A replacement proof may retain the terminal workloads of explicitly named
// predecessors. Names alone never authorize attribution to another UID.
func migrationSQLClients(migration *ptahv1alpha1.PtahMigration, jobs []batchv1.Job, pods []corev1.Pod, predecessors ...*ptahv1alpha1.PtahMigration) (map[string]operationSQLClient, error) {
	if migration == nil || migration.UID == "" || migration.Name == "" || migration.Namespace == "" {
		return nil, errors.New("SQL audit has no migration identity")
	}
	identities := map[string]bool{string(migration.UID): true}
	for _, previous := range predecessors {
		if previous == nil || previous.UID == "" || previous.Name != migration.Name || previous.Namespace != migration.Namespace || identities[string(previous.UID)] {
			return nil, errors.New("SQL audit needs distinct same-name replacement identities")
		}
		identities[string(previous.UID)] = true
	}
	return operationSQLClientsForIdentities(migration.Namespace, migration.Name, "PtahMigration", labelMigration, identities, jobs, pods)
}

func operationSQLClientsForIdentities(namespace, name, kind, resourceLabel string, identities map[string]bool, jobs []batchv1.Job, pods []corev1.Pod) (map[string]operationSQLClient, error) {
	clients := make(map[string]operationSQLClient)
	for _, pod := range pods {
		if pod.Namespace != namespace || pod.Labels[resourceLabel] != name || pod.UID == "" {
			return nil, errors.New("SQL audit Pod belongs to another resource")
		}
		if pod.Status.PodIP == "" {
			continue // No address to attribute; any received SQL still needs a client below.
		}
		address, err := netip.ParseAddr(pod.Status.PodIP)
		// A failed attempt still owns its address and any SQL it sent. Keep it
		// in the audit; operation-specific policies decide which SQL is allowed.
		if err != nil || (pod.Status.Phase != corev1.PodSucceeded && pod.Status.Phase != corev1.PodFailed) {
			return nil, errors.New("SQL audit needs terminal Pods with numeric addresses")
		}
		var owner *batchv1.Job
		for i := range jobs {
			job := &jobs[i]
			if job.UID != "" && ownedExactlyOnce(pod.OwnerReferences, "batch/v1", "Job", job.Name, job.UID) {
				if owner != nil {
					return nil, errors.New("SQL audit Pod has ambiguous Job ownership")
				}
				owner = job
			}
		}
		resourceUID := ""
		if owner != nil {
			for uid := range identities {
				if ownedExactlyOnce(owner.OwnerReferences, ptahSchemaAPIVersion, kind, name, types.UID(uid)) {
					if resourceUID != "" {
						return nil, errors.New("SQL audit Job has ambiguous resource ownership")
					}
					resourceUID = uid
				}
			}
		}
		if owner == nil || owner.Namespace != namespace || owner.Labels[resourceLabel] != name || resourceUID == "" ||
			owner.Labels[labelOperation] == "" || owner.Labels[labelOperation] != pod.Labels[labelOperation] {
			return nil, errors.New("SQL audit cannot bind the Pod and Job to the exact resource")
		}
		host := address.Unmap().String()
		if _, exists := clients[host]; exists {
			return nil, errors.New("SQL audit cannot distinguish Pods that shared an address")
		}
		clients[host] = operationSQLClient{jobUID: string(owner.UID), podUID: string(pod.UID), operation: owner.Labels[labelOperation], resourceUID: resourceUID}
	}
	if len(clients) == 0 {
		return nil, errors.New("SQL audit found no identified operation clients")
	}
	return clients, nil
}

// postgresMigrationRefusalSQL checks every received statement for the isolated
// database, including failed and rolled-back statements. Unknown clients and
// SQL from an operation other than History fail even if the database is equal.
// The caller supplies the complete append-only journal window, bounded before
// approval and after the replacement plan reaches its approval gate.
func postgresMigrationRefusalSQL(raw []byte, database string, clients map[string]operationSQLClient, lifetimes ...map[string]operationSQLLifetime) (map[string]int, error) {
	return postgresMigrationRefusalSQLForJob(raw, database, clients, "", lifetimes...)
}

func postgresMigrationRefusalSQLForJob(raw []byte, database string, clients map[string]operationSQLClient, refusedApplyJobUID string, lifetimes ...map[string]operationSQLLifetime) (map[string]int, error) {
	refusal := migrationRefusalSQL{applyJobUID: refusedApplyJobUID}
	counts, err := postgresStatementRefusalSQL(raw, database, clients, refusal.acceptsActor, refusal.postgres,
		func(statement, parameters string) bool {
			return postgresMigrationHarnessRead(statement, parameters) ||
				(refusedApplyJobUID != "" && postgresMigrationRestoreHarnessRead(statement, parameters))
		}, lifetimes...)
	if err != nil {
		return nil, err
	}
	if !refusal.complete() {
		return nil, errors.New("PostgreSQL refusal did not record the exact Apply's lock, unresolved-history read and unlock")
	}
	return counts, nil
}

func postgresStatementRefusalSQL(raw []byte, database string, clients map[string]operationSQLClient,
	acceptsActor func(operationSQLClient) bool,
	acceptsSQL func(operationSQLClient, string, string) bool,
	harnessRead func(string, string) bool,
	spans ...map[string]operationSQLLifetime,
) (map[string]int, error) {
	if database == "" || len(clients) == 0 {
		return nil, errors.New("SQL audit needs an isolated database and identified clients")
	}
	var lifetimes map[string]operationSQLLifetime
	if len(spans) > 1 {
		return nil, errors.New("SQL audit needs one exact lifetime inventory")
	}
	if len(spans) == 1 {
		lifetimes = spans[0]
		if len(lifetimes) != len(clients) {
			return nil, errors.New("SQL audit lost an identified client's lifetime")
		}
		for host := range clients {
			life, found := lifetimes[host]
			if !found || life.created.IsZero() || !life.endedBefore.After(life.created) {
				return nil, errors.New("SQL audit has an incomplete or reversed client lifetime")
			}
		}
	}
	counts := make(map[string]int)
	decoder := json.NewDecoder(bytes.NewReader(raw))
	records := 0
	for {
		var row struct {
			Timestamp    string `json:"timestamp"`
			SessionStart string `json:"session_start"`
			Host         string `json:"remote_host"`
			Database     string `json:"dbname"`
			Message      string `json:"message"`
			Statement    string `json:"statement"`
			Detail       string `json:"detail"`
		}
		if err := decoder.Decode(&row); errors.Is(err, io.EOF) {
			break
		} else if err != nil {
			return nil, errors.New("invalid or incomplete PostgreSQL statement journal")
		}
		row.Detail = postgresParameterDetail(row.Detail)
		statement := row.Statement
		messageSQL := ""
		if strings.HasPrefix(row.Message, "statement: ") {
			messageSQL = strings.TrimPrefix(row.Message, "statement: ")
			if messageSQL == "" {
				return nil, errors.New("PostgreSQL statement record lost its SQL")
			}
		} else if strings.HasPrefix(row.Message, "execute ") {
			_, messageSQL, _ = strings.Cut(row.Message, ": ")
			if messageSQL == "" {
				return nil, errors.New("PostgreSQL execution record lost its statement")
			}
		}
		if messageSQL != "" {
			if statement != "" && statement != messageSQL {
				return nil, errors.New("PostgreSQL execution and error statements disagree")
			}
			statement = messageSQL
		}
		if statement == "" {
			continue
		}
		records++
		if row.Database == "" {
			return nil, errors.New("PostgreSQL statement has no database identity")
		}
		// Kind's nodes and database share the host clock. Disambiguate an
		// address only when both the statement and its server-side connection
		// start are outside this Pod's lifetime. A late error on a connection
		// opened by the Pod remains attributable after its containers exit.
		if len(lifetimes) != 0 {
			if address, err := netip.ParseAddr(row.Host); err == nil {
				if life, found := lifetimes[address.Unmap().String()]; found {
					instant, err := time.Parse("2006-01-02 15:04:05.999999999 UTC", row.Timestamp)
					if err != nil {
						return nil, errors.New("identified SQL audit client lost its server timestamp")
					}
					sessionStart, err := time.Parse("2006-01-02 15:04:05 UTC", row.SessionStart)
					if err != nil || sessionStart.After(instant) {
						return nil, errors.New("identified SQL audit client lost its server session start")
					}
					if instant.Before(life.created) || !instant.Before(life.endedBefore) {
						if row.Database == database {
							return nil, errors.New("target SQL occurred outside its identified Pod's lifetime")
						}
						// session_start is rounded down to a whole second. An
						// overlapping second cannot establish a different owner.
						if (instant.Before(life.created) && !sessionStart.Add(time.Second).After(life.created)) ||
							(!instant.Before(life.endedBefore) && !sessionStart.Before(life.endedBefore)) {
							continue
						}
					}
				}
			}
		}
		if row.Database != database {
			if address, err := netip.ParseAddr(row.Host); err == nil {
				if _, identified := clients[address.Unmap().String()]; identified {
					return nil, errors.New("identified SQL audit client reached an undeclared database")
				}
			}
			continue
		}
		address, err := netip.ParseAddr(row.Host)
		if err != nil {
			return nil, errors.New("isolated-database SQL has no numeric client address")
		}
		host := address.Unmap().String()
		if host == "127.0.0.1" && harnessRead != nil && harnessRead(statement, row.Detail) {
			counts[host]++
			continue
		}
		client, found := clients[host]
		if !found || !acceptsActor(client) {
			return nil, fmt.Errorf("isolated-database SQL record %d has no authorized diagnostic Job and Pod", records)
		}
		if !acceptsSQL(client, statement, row.Detail) {
			// Do not include SQL or parameters: either can contain credentials.
			return nil, fmt.Errorf("isolated-database SQL record %d is outside the permitted diagnostics", records)
		}
		counts[host]++
	}
	if records == 0 {
		return nil, errors.New("PostgreSQL statement journal has no received SQL")
	}
	operatorRecords := 0
	for host, count := range counts {
		if host != "127.0.0.1" {
			operatorRecords += count
		}
	}
	if operatorRecords == 0 {
		return nil, errors.New("PostgreSQL refusal window did not observe its diagnostic control")
	}
	return counts, nil
}

// postgresParameterDetail spells a statement's bound parameters the way the
// contracts write them. PostgreSQL 17 logs them as "Parameters: $1 = 'x'", and
// 16 and 15 log the same detail as "parameters: $1 = 'x'": measured on 17.11,
// 16.15 and 15.19 with the same executor command. Only that one prefix is rewritten, so
// the SQL, the values and every other spelling are still compared byte for byte.
func postgresParameterDetail(detail string) string {
	if values, found := strings.CutPrefix(detail, "parameters: "); found {
		return "Parameters: " + values
	}
	return detail
}

// The harness checks the unchanged database from inside the server container.
// Its exact read-only queries are permitted only on loopback. They cannot
// authorize a runner's SQL or excuse other local statements.
func postgresMigrationHarnessRead(statement, parameters string) bool {
	if parameters != "" {
		return false
	}
	switch statement {
	case "SELECT count(*) FROM schema_migrations",
		"SELECT count(*) FROM information_schema.tables WHERE table_schema='public' AND table_name='schema_migrations'",
		"SELECT count(*) FROM information_schema.tables WHERE table_schema='public' AND table_name='e2e_migration_widgets'":
		return true
	}
	return false
}

// This is the exact default-table History contract used by these fixtures at
// the pinned Ptah source, not a SQL classifier. In particular SELECT, WITH,
// comments, additional statements and changed parameters receive no exception.
// History reads the revision table only after asking whether it exists; the
// Apply that shares these statements may still create the empty table. Neither
// may change rows. See testdata/e2e/readings/postgresql-migration-history-audit.md.
func postgresMigrationHistoryStatement(statement, parameters string) bool {
	if parameters == "" {
		switch statement {
		case "-- ping", "SELECT version()", "SELECT current_schema()",
			"SELECT EXISTS (SELECT 1 FROM pg_extension WHERE extname = 'timescaledb')",
			postgresSearchPathRead, postgresSessionRead, postgresHistoryCreate, postgresHistoryRead, postgresHistoryColumnsProbe:
			return true
		}
	}
	// Since Ptah v0.30.0 History also asks whether the repeatable migration
	// record exists, and reads it only where it does, which no fixture's does.
	if statement == postgresHistoryExists && (parameters == "Parameters: $1 = 'public', $2 = 'schema_migrations'" ||
		parameters == "Parameters: $1 = 'public', $2 = 'schema_migrations_repeatable'") {
		return true
	}
	const tableParameters = "Parameters: $1 = 'public', $2 = 'schema_migrations'"
	if parameters == tableParameters && (statement == postgresHistoryOwner || statement == postgresHistoryVersionType) {
		return true
	}
	if statement == postgresHistoryColumn {
		for _, column := range []string{"state", "applied", "total", "error", "error_stmt", "execution_time_ms", "checksum"} {
			if parameters == tableParameters+", $3 = '"+column+"'" {
				return true
			}
		}
	}
	return false
}

// Ptah v0.17.0 reads the session's search path when it connects, so it can
// resolve an unqualified name the way PostgreSQL does.
const postgresSearchPathRead = `SELECT s FROM unnest(current_schemas(false)) WITH ORDINALITY AS path(s, n) ORDER BY n`

// Ptah v0.44.0 reads the session's schema, login and search_path once more
// when it opens the migrator, and names the revision table by its schema,
// which it passes to the existence check as a parameter.
const postgresSessionRead = `SELECT current_schema(), current_user, current_setting('search_path')`

const postgresHistoryExists = `SELECT COUNT(*)
FROM information_schema.tables
WHERE table_schema = $1 AND table_name = $2 AND table_type = 'BASE TABLE'`

// History reads the revision table's columns from an empty result.
const postgresHistoryColumnsProbe = `SELECT * FROM "public"."schema_migrations" WHERE 1 = 0`

const postgresHistoryOwner = `SELECT
  pg_catalog.pg_get_userbyid(c.relowner),
  current_user,
  pg_catalog.pg_get_userbyid(c.relowner) = current_user
FROM pg_catalog.pg_class AS c
JOIN pg_catalog.pg_namespace AS n ON n.oid = c.relnamespace
WHERE n.nspname = COALESCE(NULLIF($1, ''), pg_catalog.current_schema())
  AND c.relname = $2`

const postgresHistoryVersionType = `
SELECT data_type
FROM information_schema.columns
WHERE table_schema = COALESCE(NULLIF($1, ''), current_schema())
  AND table_name = $2 AND column_name = 'version'`

const postgresHistoryColumn = `
SELECT COUNT(*)
FROM information_schema.columns
WHERE table_schema = COALESCE(NULLIF($1, ''), current_schema())
  AND table_name = $2 AND column_name = $3`

const postgresHistoryCreate = `CREATE TABLE IF NOT EXISTS "public"."schema_migrations" (
    version BIGINT PRIMARY KEY,
    description TEXT NOT NULL,
    applied_at TIMESTAMP NOT NULL,
    state VARCHAR(32) NOT NULL DEFAULT 'applied',
    applied INTEGER NOT NULL DEFAULT 1,
    total INTEGER NOT NULL DEFAULT 1,
    error TEXT NULL,
    error_stmt TEXT NULL,
    execution_time_ms BIGINT NOT NULL DEFAULT 0,
    checksum VARCHAR(64) NOT NULL DEFAULT ''
)`

const postgresHistoryRead = `SELECT version, description, state, applied, total, COALESCE(error, ''), COALESCE(error_stmt, ''), execution_time_ms, checksum, applied_at
FROM "public"."schema_migrations"
ORDER BY version`
