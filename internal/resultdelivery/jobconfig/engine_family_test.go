package jobconfig_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	batchv1 "k8s.io/api/batch/v1"

	"github.com/stokaro/ptah-operator/internal/resultdelivery"
	"github.com/stokaro/ptah-operator/internal/resultdelivery/jobconfig"
	"github.com/stokaro/ptah-operator/internal/runner"
	"github.com/stokaro/ptah-operator/internal/workload"
)

// The identity a Pod token carries names the family of the Job's engine, so a
// Job spelled pgx or mariadb gets the identity a PostgreSQL or MySQL Job gets,
// and one spelled as no family gets none.
func TestPodTokenIdentityNamesTheEngineFamily(t *testing.T) {
	trust := tokenServerTrust(t)
	for _, row := range []struct {
		engine, family string
	}{
		{"PostgreSQL", "postgresql"},
		{"pgx", "postgresql"},
		{"postgres", "postgresql"},
		{"MySQL", "mysql"},
		{"mariadb", "mysql"},
		{"oracle", ""},
	} {
		t.Run(row.engine, func(t *testing.T) {
			data, err := os.ReadFile(filepath.Join("..", "..", "workload", "testdata", "jobs", "schema-observe.json"))
			if err != nil {
				t.Fatal(err)
			}
			job := &batchv1.Job{}
			if err := json.Unmarshal(data, job); err != nil {
				t.Fatal(err)
			}
			spelled := 0
			for i, env := range job.Spec.Template.Spec.Containers[0].Env {
				if env.Name == runner.EnvExpectedDatabaseEngine {
					job.Spec.Template.Spec.Containers[0].Env[i].Value = row.engine
					spelled++
				}
			}
			if spelled != 1 {
				t.Fatalf("the golden Observe Job carries %d engines, want 1", spelled)
			}
			err = jobconfig.AttachPodToken(job, job.OwnerReferences[0].UID, 2, job.Annotations[workload.AnnotationOperationID],
				"https://receiver.operator.svc:9444", trust)
			if row.family == "" {
				if err == nil {
					t.Fatalf("a Job spelled %q got a result identity", row.engine)
				}
				return
			}
			if err != nil {
				t.Fatalf("AttachPodToken() under engine %q = %v", row.engine, err)
			}
			var template resultdelivery.Identity
			for _, env := range job.Spec.Template.Spec.Containers[0].Env {
				if env.Name == jobconfig.IdentityTemplate {
					if err := json.Unmarshal([]byte(env.Value), &template); err != nil {
						t.Fatal(err)
					}
				}
			}
			if template.Engine != row.family {
				t.Fatalf("a Job spelled %q carries identity engine %q, want %q", row.engine, template.Engine, row.family)
			}
		})
	}
}
