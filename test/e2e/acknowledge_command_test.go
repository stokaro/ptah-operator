package e2e

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"k8s.io/client-go/tools/clientcmd"
	clientcmdapi "k8s.io/client-go/tools/clientcmd/api"
)

// The report kubectl ptah acknowledge --wait prints when the operator takes
// the acknowledgment, as the plugin's own test writes it, and what it names.
const (
	akNamespace      = "demo"
	akAcknowledgment = "storefront-accounted-for"
	akPerson         = "alice@example.com"
)

var akOperation = "sha256:" + strings.Repeat("d", 64)

func akReport(t *testing.T) string {
	t.Helper()
	content, err := os.ReadFile(filepath.Join("..", "..", "cmd", "kubectl-ptah", "testdata", "acknowledge", "consumed.txt"))
	if err != nil {
		t.Fatal(err)
	}
	return string(content)
}

func TestAcknowledgeCommandReport(t *testing.T) {
	t.Parallel()
	report := akReport(t)
	if err := acknowledgeCommandReport(report, akNamespace, akAcknowledgment, akPerson, akOperation); err != nil {
		t.Fatalf("the report the plugin prints was refused: %v\n%s", err, report)
	}
	for name, test := range map[string]struct {
		report                                       string
		namespace, acknowledgment, person, operation string
	}{
		// Admission stamps who sent the request: an administrator's run
		// would read as an acknowledgment, by the wrong person.
		"stamped as another identity": {report: report, person: "kubernetes-admin"},
		"another acknowledgment":      {report: report, acknowledgment: "storefront-other"},
		"another namespace":           {report: report, namespace: "team-a"},
		"another run":                 {report: report, operation: "sha256:" + strings.Repeat("e", 64)},
		"answered Stale": {report: strings.Replace(report, "Consumed=True (RunAcknowledged)",
			"Stale=True (RunNotUnresolved)", 1)},
		// The answer without the resolution in the person's name: a run a
		// history read settled names no acknowledgment.
		"settled by a read": {report: strings.Replace(report, "by acknowledgment "+akAcknowledgment+" from "+akPerson,
			"by a history read", 1)},
		"no report": {report: ""},
	} {
		namespace, acknowledgment, person, operation := akNamespace, akAcknowledgment, akPerson, akOperation
		if test.namespace != "" {
			namespace = test.namespace
		}
		if test.acknowledgment != "" {
			acknowledgment = test.acknowledgment
		}
		if test.person != "" {
			person = test.person
		}
		if test.operation != "" {
			operation = test.operation
		}
		if err := acknowledgeCommandReport(test.report, namespace, acknowledgment, person, operation); err == nil {
			t.Errorf("%s: the report was accepted", name)
		}
	}
}

func TestAcknowledgeRefusedByAuthorizer(t *testing.T) {
	t.Parallel()
	const person = "e2e-acknowledger-postgresql@example.test"
	readRefused := `kubectl-ptah: read ptahmigration/orders in namespace e2e: ptahmigrations.ptah.run "orders" is forbidden: ` +
		`User "e2e-acknowledger-postgresql@example.test" cannot get resource "ptahmigrations" in API group "ptah.run" in the namespace "e2e"` +
		"\nNothing was written. acknowledge needs get on ptahmigrations and create on ptahmigrationrunacknowledgments in namespace e2e.\n"
	createRefused := `kubectl-ptah: ptahmigrationrunacknowledgments.ptah.run is forbidden: User "e2e-acknowledger-postgresql@example.test" ` +
		`cannot create resource "ptahmigrationrunacknowledgments" in API group "ptah.run" in the namespace "e2e"` +
		"\nNothing was written.\nacknowledge needs get on ptahmigrations and create on ptahmigrationrunacknowledgments in namespace e2e.\n"
	for name, test := range map[string]struct {
		code   int
		stderr string
		retry  bool
	}{
		"the read, before the binding reached the authorizer":   {code: 1, stderr: readRefused, retry: true},
		"the create, before the binding reached the authorizer": {code: 5, stderr: createRefused, retry: true},
		// Nothing below is lag: each is an answer the row has to report.
		"admission's refusal": {code: 5, stderr: `kubectl-ptah: admission webhook "vmigrationrunacknowledgment.operator.ptah.run" denied ` +
			"the request: referenced migration records no unresolved run\nNothing was written.\n"},
		"another identity":      {code: 5, stderr: strings.ReplaceAll(createRefused, person, "kubernetes-admin")},
		"the read, as exit 5":   {code: 5, stderr: readRefused},
		"the create, as exit 1": {code: 1, stderr: createRefused},
		"an unknown outcome":    {code: 6, stderr: createRefused},
		"the read failing else": {code: 1, stderr: "kubectl-ptah: read ptahmigration/orders in namespace e2e: connection refused\nNothing was written.\n"},
		"a stale answer":        {code: 8, stderr: readRefused},
		"a run that wrote":      {code: 0, stderr: createRefused},
	} {
		if got := acknowledgeRefusedByAuthorizer(test.code, test.stderr, person); got != test.retry {
			t.Errorf("%s: retry = %t, want %t", name, got, test.retry)
		}
	}
}

// The kubeconfig acts as the person with the administrator's credentials:
// the user entry is copied whole, so a client built from it carries both the
// credential and the impersonation.
func TestImpersonatingKubeconfig(t *testing.T) {
	t.Parallel()
	admin := func() *clientcmdapi.Config {
		config := clientcmdapi.NewConfig()
		config.Clusters["kind-ptah"] = &clientcmdapi.Cluster{Server: "https://127.0.0.1:6443", CertificateAuthorityData: []byte("ca")}
		config.Clusters["other"] = &clientcmdapi.Cluster{Server: "https://other.example:6443"}
		config.AuthInfos["kind-ptah"] = &clientcmdapi.AuthInfo{ClientCertificateData: []byte("cert"), ClientKeyData: []byte("key")}
		config.AuthInfos["other"] = &clientcmdapi.AuthInfo{Token: "other-token"}
		config.Contexts["kind-ptah"] = &clientcmdapi.Context{Cluster: "kind-ptah", AuthInfo: "kind-ptah"}
		config.Contexts["other"] = &clientcmdapi.Context{Cluster: "other", AuthInfo: "other"}
		config.CurrentContext = "kind-ptah"
		return config
	}
	source := admin()
	config, err := impersonatingKubeconfig(source, "alice@example.com", []string{"e2e:acknowledgers"})
	if err != nil {
		t.Fatal(err)
	}
	// Written and read back, as the plugin reads it.
	path := filepath.Join(t.TempDir(), "kubeconfig")
	if err := clientcmd.WriteToFile(*config, path); err != nil {
		t.Fatal(err)
	}
	rest, err := clientcmd.NewNonInteractiveDeferredLoadingClientConfig(&clientcmd.ClientConfigLoadingRules{ExplicitPath: path},
		&clientcmd.ConfigOverrides{}).ClientConfig()
	if err != nil {
		t.Fatal(err)
	}
	if rest.Host != "https://127.0.0.1:6443" || string(rest.CAData) != "ca" || string(rest.CertData) != "cert" ||
		string(rest.KeyData) != "key" || rest.BearerToken != "" {
		t.Fatalf("the kubeconfig reaches %s with CA %q, certificate %q, key %q, token %q", rest.Host, rest.CAData, rest.CertData,
			rest.KeyData, rest.BearerToken)
	}
	if rest.Impersonate.UserName != "alice@example.com" || len(rest.Impersonate.Groups) != 1 ||
		rest.Impersonate.Groups[0] != "e2e:acknowledgers" {
		t.Fatalf("the kubeconfig impersonates %+v", rest.Impersonate)
	}
	if source.AuthInfos["kind-ptah"].Impersonate != "" {
		t.Fatal("building the kubeconfig changed the administrator's own entry")
	}

	for name, broken := range map[string]func(*clientcmdapi.Config){
		"no current context":  func(c *clientcmdapi.Config) { c.CurrentContext = "missing" },
		"a context's cluster": func(c *clientcmdapi.Config) { delete(c.Clusters, "kind-ptah") },
		"a context's user":    func(c *clientcmdapi.Config) { delete(c.AuthInfos, "kind-ptah") },
	} {
		config := admin()
		broken(config)
		if _, err := impersonatingKubeconfig(config, "alice@example.com", nil); err == nil {
			t.Errorf("%s: a kubeconfig was built", name)
		}
	}
	if _, err := impersonatingKubeconfig(admin(), "", []string{"e2e:acknowledgers"}); err == nil {
		t.Error("a kubeconfig that impersonates nobody was built")
	}
}
