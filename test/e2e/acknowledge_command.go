package e2e

import (
	"errors"
	"fmt"
	"strings"

	"k8s.io/client-go/tools/clientcmd"
	clientcmdapi "k8s.io/client-go/tools/clientcmd/api"
)

// The readings the acknowledgment row holds kubectl ptah acknowledge to. The
// row runs the command as a person the release's approver role was bound to a
// moment before, and that binding reaches each API server's authorizer on its
// own clock.

// acknowledgerContext names the one context, cluster and user of the
// kubeconfig impersonatingKubeconfig writes.
const acknowledgerContext = "e2e-acknowledger"

// impersonatingKubeconfig is a kubeconfig that acts as user, in groups, with
// the credentials of the current context of config. The plugin takes no
// impersonation flags, so the person is a kubeconfig of their own. The user
// entry is copied whole and impersonation added to it: an entry that carried
// only the impersonation would carry no credential to impersonate with.
func impersonatingKubeconfig(config *clientcmdapi.Config, user string, groups []string) (*clientcmdapi.Config, error) {
	if user == "" {
		return nil, errors.New("no user to impersonate")
	}
	current, ok := config.Contexts[config.CurrentContext]
	if !ok {
		return nil, fmt.Errorf("the kubeconfig has no current context %q", config.CurrentContext)
	}
	cluster, ok := config.Clusters[current.Cluster]
	if !ok {
		return nil, fmt.Errorf("context %q names cluster %q, which the kubeconfig does not define", config.CurrentContext, current.Cluster)
	}
	credentials, ok := config.AuthInfos[current.AuthInfo]
	if !ok {
		return nil, fmt.Errorf("context %q names user %q, which the kubeconfig does not define", config.CurrentContext, current.AuthInfo)
	}
	acting := credentials.DeepCopy()
	acting.Impersonate, acting.ImpersonateGroups = user, append([]string(nil), groups...)
	acting.ImpersonateUID, acting.ImpersonateUserExtra = "", nil
	out := clientcmdapi.NewConfig()
	out.Clusters[acknowledgerContext] = cluster.DeepCopy()
	out.AuthInfos[acknowledgerContext] = acting
	out.Contexts[acknowledgerContext] = &clientcmdapi.Context{Cluster: acknowledgerContext, AuthInfo: acknowledgerContext}
	out.CurrentContext = acknowledgerContext
	if err := clientcmd.Validate(*out); err != nil {
		return nil, err
	}
	return out, nil
}

// acknowledgeRefusedByAuthorizer is a run of kubectl ptah acknowledge that
// Kubernetes RBAC stopped before it wrote, for this person: exit 1 when it
// could not read the migration, exit 5 when it could not create the
// acknowledgment. Until the RoleBinding reaches the API server that answers,
// that is the answer the person gets, and running the command again is safe
// because nothing was stored. Admission's refusal, another identity's, an
// unknown outcome and every other exit are answers about the operator and end
// the row.
func acknowledgeRefusedByAuthorizer(code int, stderr, person string) bool {
	user := fmt.Sprintf("User %q cannot ", person)
	switch code {
	case 1:
		return strings.Contains(stderr, user+`get resource "ptahmigrations"`)
	case 5:
		return strings.Contains(stderr, user+`create resource "ptahmigrationrunacknowledgments"`) &&
			strings.Contains(stderr, "Nothing was written.")
	default:
		return false
	}
}

// acknowledgeCommandReport is the report of kubectl ptah acknowledge --wait
// that wrote the acknowledgment named, of the operation named, stamped by
// admission as person, and saw the operator take it in that person's name.
// It returns what the report does not say.
func acknowledgeCommandReport(stdout, namespace, acknowledgment, person, operation string) error {
	for _, want := range []string{
		fmt.Sprintf("\n  Operation: %s\n", operation),
		fmt.Sprintf("\nAcknowledged: PtahMigrationRunAcknowledgment %s/%s, recorded by admission as %s at ", namespace, acknowledgment, person),
		fmt.Sprintf("\nIt names operation %s of migration ", operation),
		fmt.Sprintf("\nThe operator took acknowledgment %s: Consumed=True (RunAcknowledged): ", acknowledgment),
		"\n  Settled run: ",
		fmt.Sprintf(" run %s, by acknowledgment %s from %s at ", operation, acknowledgment, person),
	} {
		if !strings.Contains(stdout, want) {
			return fmt.Errorf("the report does not say %q", strings.TrimSpace(want))
		}
	}
	return nil
}
