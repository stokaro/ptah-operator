package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/spf13/pflag"

	operatorv1alpha1 "github.com/stokaro/ptah-operator/api/v1alpha1"
	"github.com/stokaro/ptah-operator/internal/realmview"
)

// realmCommand prints one database realm's census as the operator takes it:
// the realm, every resource that names it, which of them count and which the
// realm refuses, and whether the claimants contest it. It reads with the
// caller's permissions; it changes nothing.
func realmCommand(ctx context.Context, arguments []string, stdout, stderr io.Writer) int {
	flags := pflag.NewFlagSet("kubectl ptah realm", pflag.ContinueOnError)
	flags.SetOutput(stderr)
	flags.Usage = func() { usage(stderr) }

	var (
		key         = flags.String("key", "", "a coordination key: read its realm in one namespace instead of a PtahRealm's")
		engine      = flags.String("engine", "", "with --key: the engine the key's realm is for")
		output      = flags.StringP("output", "o", string(realmview.Text), "output format: text or json")
		namespace   = flags.StringP("namespace", "n", "", "with --key: the key's namespace (default: the kubeconfig context's)")
		kubeconfig  = flags.String("kubeconfig", "", "path to a kubeconfig file (default: KUBECONFIG, then ~/.kube/config)")
		kubeContext = flags.String("context", "", "kubeconfig context to use (default: the current one)")
		timeout     = flags.Duration("timeout", 30*time.Second, "how long to wait for the API server")
	)
	if err := flags.Parse(arguments); err != nil {
		if errors.Is(err, pflag.ErrHelp) {
			return exitOK
		}
		fmt.Fprintf(stderr, "kubectl-ptah: %v\n", err)
		return exitUsage
	}
	target := realmview.Target{Key: *key, Engine: operatorv1alpha1.DatabaseEngine(*engine)}
	switch {
	case *key == "" && flags.NArg() != 1:
		fmt.Fprintf(stderr, "kubectl-ptah: name one PtahRealm, or a coordination key with --key\n\n")
		usage(stderr)
		return exitUsage
	case *key != "" && flags.NArg() != 0:
		fmt.Fprintf(stderr, "kubectl-ptah: name a PtahRealm or a coordination key, not both\n")
		return exitUsage
	case *key == "" && (*engine != "" || *namespace != ""):
		// A PtahRealm is cluster-scoped and names its own engine, so either
		// flag would be read as narrowing a census that it cannot narrow.
		fmt.Fprintf(stderr, "kubectl-ptah: a PtahRealm names its own engine and namespaces; --engine and -n go with --key\n")
		return exitUsage
	case *key == "":
		target.Realm = flags.Arg(0)
	}
	format := realmview.Format(*output)
	if !knownRealmFormat(format) {
		fmt.Fprintf(stderr, "kubectl-ptah: unknown output format %q; it is one of %v\n", *output, realmview.Formats)
		return exitUsage
	}

	// A target the command line names whole is checked before the kubeconfig
	// is read, so a name no realm can have exits 2 whatever the kubeconfig
	// holds. A key without -n is a realm in the kubeconfig context's
	// namespace, and is checked once that is known.
	if target.Key == "" || *namespace != "" {
		target.Namespace = *namespace
		if err := target.Validate(); err != nil {
			fmt.Fprintf(stderr, "kubectl-ptah: %v\n", err)
			return exitUsage
		}
	}
	reader, resolved, err := connector(*kubeconfig, *kubeContext, *namespace, *timeout)
	if err != nil {
		fmt.Fprintf(stderr, "kubectl-ptah: %v\n", err)
		return exitFailed
	}
	if target.Key != "" && *namespace == "" {
		if resolved == "" {
			fmt.Fprintf(stderr, "kubectl-ptah: no namespace for the key: pass -n or set one in the kubeconfig context\n")
			return exitFailed
		}
		target.Namespace = resolved
		if err := target.Validate(); err != nil {
			fmt.Fprintf(stderr, "kubectl-ptah: %v\n", err)
			return exitUsage
		}
	}

	ctx, cancel := context.WithTimeout(ctx, *timeout)
	defer cancel()

	view, err := realmview.Load(ctx, reader, target)
	if err != nil {
		fmt.Fprintf(stderr, "kubectl-ptah: %v\n", err)
		return exitFailed
	}
	if err := realmview.Render(stdout, view, format); err != nil {
		fmt.Fprintf(stderr, "kubectl-ptah: write the realm: %v\n", err)
		return exitFailed
	}
	// The census is printed either way: the resources that name a PtahRealm
	// nobody created are what a reader of this exit status is looking for.
	if view.Absent() {
		if view.Realm != nil {
			fmt.Fprintf(stderr, "kubectl-ptah: no PtahRealm %s exists\n", target.Realm)
		} else {
			fmt.Fprintf(stderr, "kubectl-ptah: no PtahSchema or PtahMigration in namespace %s names coordination key %s for %s\n",
				target.Namespace, target.Key, target.Engine)
		}
		return exitAbsent
	}
	return exitOK
}

func knownRealmFormat(format realmview.Format) bool {
	for _, candidate := range realmview.Formats {
		if candidate == format {
			return true
		}
	}
	return false
}
