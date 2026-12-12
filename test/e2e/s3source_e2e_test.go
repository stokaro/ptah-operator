//go:build e2e

package e2e

import (
	"context"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/client-go/tools/portforward"
	"k8s.io/client-go/transport/spdy"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"

	ptahv1alpha1 "github.com/stokaro/ptah-operator/api/v1alpha1"
	"github.com/stokaro/ptah-operator/test/e2e/harness"
	"github.com/stokaro/ptah-operator/test/e2e/phases"
	"github.com/stokaro/ptah-operator/test/e2e/s3fixture"
)

// TestS3Sources is the s3-sources phase.
func TestS3Sources(t *testing.T) {
	run, inputs := harness.Begin(t, phases.S3Sources)
	c := newS3Run(t, run, inputs)
	for _, scenario := range []struct {
		name string
		body func()
	}{
		{"s3-schema", c.schemaFromAPrivateBucket},
		{"s3-migration", c.migrationFromAPublicBucket},
		{"s3-overwritten", c.overwrittenWithoutVersions},
		{"s3-largest-object", c.largestObject},
		{"s3-credential-refused", c.credentialRefused},
		{"s3-endpoint-refused", c.endpointRefused},
		{"s3-source-policy", c.sourcePolicy},
	} {
		if !run.Scenario(scenario.name, c.scenario(scenario.body)) {
			return
		}
	}
	c.finish()
	run.Logf("e2e S3 sources: PASS a schema and a migration sequence from S3 objects pinned by digest, against MinIO")
}

// s3Run is what the S3 source proofs share. Each scenario runs as a subtest,
// and t is that subtest while it runs.
type s3Run struct {
	t      *testing.T
	parent *testing.T
	ctx    context.Context
	in     phases.S3SourceInputs

	cluster  *harness.Cluster
	engine   migrationEngine
	password string
	// scanner looks for the database password, the root user's secret key
	// and the wrong one in whatever the phase prints.
	scanner credentialScanner

	host, endpoint string
	keys           gitServerKeys
	rootSecret     string
	wrongSecret    string
	client         *s3fixture.Client
	trace          *s3fixture.Trace
	stopForward    func()
	// versions is the version the server gave each object the phase stored
	// in a bucket that keeps versions, by bucket and key.
	versions map[string]string
}

func newS3Run(t *testing.T, run *harness.Run, in phases.S3SourceInputs) *s3Run {
	t.Helper()
	c := &s3Run{t: t, parent: t, ctx: run.Context(), in: in, versions: map[string]string{}}
	t.Cleanup(c.cleanup)
	if info, err := os.Stat(in.Kubeconfig); err != nil || !info.Mode().IsRegular() {
		c.fatalf("E2E_KUBECONFIG does not name a file")
	}
	var err error
	if c.engine, err = migrationEngineFor("postgresql"); err != nil {
		c.fatalf("%v", err)
	}
	if c.cluster, err = harness.Connect(in.Kubeconfig); err != nil {
		c.fatalf("%v", err)
	}
	secret := &corev1.Secret{}
	if err := c.get(c.engine.sourceSecret, secret); err != nil {
		c.fatalf("the data plane PostgreSQL Secret %s could not be read", c.engine.sourceSecret)
	}
	if c.password = string(secret.Data["password"]); c.password == "" {
		c.fatalf("the data plane PostgreSQL Secret carries no password")
	}
	c.host = s3Server + "." + in.TestNamespace + ".svc"
	c.endpoint = "https://" + c.host
	c.keys, err = newGitServerKeys(c.host, c.host)
	c.check(err, "generate the server's keys")
	c.rootSecret = c.keys.Token
	wrong := make([]byte, 20)
	_, err = rand.Read(wrong)
	c.check(err, "generate the wrong secret key")
	c.wrongSecret = hex.EncodeToString(wrong)
	if c.scanner, err = newCredentialScanner(c.password, c.rootSecret, c.wrongSecret); err != nil {
		c.fatalf("build the credential scanner: %v", err)
	}
	c.standUp()
	return c
}

func (c *s3Run) scenario(body func()) func(*testing.T) {
	return func(t *testing.T) {
		c.t = t
		defer func() { c.t = c.parent }()
		body()
	}
}

func (c *s3Run) fatalf(format string, arguments ...any) {
	c.t.Helper()
	c.t.Fatalf("e2e S3 sources: "+format, arguments...)
}

func (c *s3Run) logf(format string, arguments ...any) {
	c.t.Helper()
	c.t.Logf("e2e S3 sources: "+format, arguments...)
}

func (c *s3Run) check(err error, format string, arguments ...any) {
	c.t.Helper()
	if err != nil {
		c.fatalf("%s: %s", fmt.Sprintf(format, arguments...), c.scanned(err.Error()))
	}
}

func (c *s3Run) key(name string) types.NamespacedName {
	return types.NamespacedName{Namespace: c.in.TestNamespace, Name: name}
}

func (c *s3Run) meta(name string) metav1.ObjectMeta {
	return metav1.ObjectMeta{Namespace: c.in.TestNamespace, Name: name}
}

func (c *s3Run) get(name string, object client.Object) error {
	return c.cluster.Client.Get(c.ctx, c.key(name), object)
}

func (c *s3Run) create(document map[string]any) error {
	return c.cluster.Client.Create(c.ctx, &unstructured.Unstructured{Object: document},
		client.FieldOwner(harness.FieldOwner), client.FieldValidation("Strict"))
}

// put creates object, or replaces what an earlier run of the phase left.
func (c *s3Run) put(object client.Object) {
	c.t.Helper()
	err := c.cluster.Client.Create(c.ctx, object, client.FieldOwner(harness.FieldOwner))
	if apierrors.IsAlreadyExists(err) {
		current := object.DeepCopyObject().(client.Object)
		c.check(c.cluster.Client.Get(c.ctx, client.ObjectKeyFromObject(object), current), "read %s", object.GetName())
		object.SetResourceVersion(current.GetResourceVersion())
		err = c.cluster.Client.Update(c.ctx, object, client.FieldOwner(harness.FieldOwner))
	}
	c.check(err, "store %s", object.GetName())
}

func (c *s3Run) wait(what string, check func() (bool, string)) {
	c.t.Helper()
	err := harness.Wait(c.ctx, what, waitTimeout, 3*time.Second, func(context.Context) (bool, string, error) {
		done, observed := check()
		return done, c.scanned(observed), nil
	})
	c.check(err, "wait for %s", what)
}

// scanned is what the phase may print of text that came from a status or a
// server: the text, or a notice that it matched a protected credential.
func (c *s3Run) scanned(text string) string {
	if !c.scanner.ready() || c.scanner.leaks([]byte(text)) {
		return "the reading is withheld: it could not be scanned or matched a protected credential"
	}
	return text
}

// keyPair is a Secret holding the root user's key pair, granted the server
// and the phase's CA, and bucket when one is named.
func (c *s3Run) keyPair(name, host, bucket, secretKey string) *corev1.Secret {
	data := map[string][]byte{
		ptahv1alpha1.S3AccessKeyIDSecretKey:     []byte(s3RootUser),
		ptahv1alpha1.S3SecretAccessKeySecretKey: []byte(secretKey),
		ptahv1alpha1.S3HostSecretKey:            []byte(host),
		ptahv1alpha1.S3CASHA256SecretKey:        []byte(grantDigest(c.keys.CAPEM)),
	}
	if bucket != "" {
		data[ptahv1alpha1.S3BucketSecretKey] = []byte(bucket)
	}
	return &corev1.Secret{ObjectMeta: c.meta(name), Data: data}
}

// standUp runs MinIO from the fixture image with the phase's certificate,
// reaches it through a port forward, creates the buckets, stores every
// object the rows read, and opens the trace the rows read requests from.
func (c *s3Run) standUp() {
	c.t.Helper()
	c.put(&corev1.Secret{ObjectMeta: c.meta(s3ServerSecret), Data: map[string][]byte{
		"public.crt": c.keys.CertificatePEM, "private.key": c.keys.KeyPEM, "ca.crt": c.keys.CAPEM,
	}})
	c.put(&corev1.Secret{ObjectMeta: c.meta(s3RootSecret), Data: map[string][]byte{
		"user": []byte(s3RootUser), "password": []byte(c.rootSecret),
	}})
	c.put(&corev1.ConfigMap{ObjectMeta: c.meta(s3CAConfigMap), Data: map[string]string{"ca.pem": string(c.keys.CAPEM)}})
	c.put(c.keyPair(s3PrivateKeys, c.host, s3PrivateBucket, c.rootSecret))
	c.put(c.keyPair(s3OtherBucketKeys, c.host, s3OtherBucket, c.rootSecret))
	c.put(c.keyPair(s3CAPinKeys, c.host, s3PrivateBucket, c.rootSecret))
	c.put(c.keyPair(s3WrongSecretKeys, c.host, s3PrivateBucket, c.wrongSecret))

	labels := map[string]string{"app.kubernetes.io/name": s3Server}
	mode := int32(0o440)
	root := func(key string) *corev1.EnvVarSource {
		return &corev1.EnvVarSource{SecretKeyRef: &corev1.SecretKeySelector{
			LocalObjectReference: corev1.LocalObjectReference{Name: s3RootSecret}, Key: key,
		}}
	}
	scratch := func(name string) corev1.Volume {
		return corev1.Volume{Name: name, VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{}}}
	}
	c.put(&appsv1.Deployment{ObjectMeta: c.meta(s3Server), Spec: appsv1.DeploymentSpec{
		Replicas: ptr.To(int32(1)), Selector: &metav1.LabelSelector{MatchLabels: labels},
		Strategy: appsv1.DeploymentStrategy{Type: appsv1.RecreateDeploymentStrategyType},
		Template: corev1.PodTemplateSpec{ObjectMeta: metav1.ObjectMeta{Labels: labels}, Spec: corev1.PodSpec{
			AutomountServiceAccountToken: ptr.To(false), EnableServiceLinks: ptr.To(false),
			ImagePullSecrets: []corev1.LocalObjectReference{{Name: registryPullSecret}},
			SecurityContext: &corev1.PodSecurityContext{
				RunAsNonRoot: ptr.To(true), RunAsUser: ptr.To(int64(65532)), RunAsGroup: ptr.To(int64(65532)), FSGroup: ptr.To(int64(65532)),
				SeccompProfile: &corev1.SeccompProfile{Type: corev1.SeccompProfileTypeRuntimeDefault},
			},
			Containers: []corev1.Container{{
				Name: "minio", Image: c.in.FixtureImage, ImagePullPolicy: corev1.PullIfNotPresent,
				Command: []string{"/e2e-minio"},
				Args:    []string{"server", "/data", "--address", ":9000", "--certs-dir", "/certs", "--quiet"},
				Env: []corev1.EnvVar{
					{Name: "MINIO_ROOT_USER", ValueFrom: root("user")},
					{Name: "MINIO_ROOT_PASSWORD", ValueFrom: root("password")},
					{Name: "MINIO_BROWSER", Value: "off"},
					{Name: "MINIO_UPDATE", Value: "off"},
					{Name: "HOME", Value: "/home/minio"},
				},
				Ports: []corev1.ContainerPort{{Name: "s3", ContainerPort: 9000}},
				ReadinessProbe: &corev1.Probe{ProbeHandler: corev1.ProbeHandler{HTTPGet: &corev1.HTTPGetAction{
					Path: "/minio/health/ready", Port: intstr.FromInt32(9000), Scheme: corev1.URISchemeHTTPS,
				}}, PeriodSeconds: 2},
				Resources: corev1.ResourceRequirements{
					Requests: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("100m"), corev1.ResourceMemory: resource.MustParse("256Mi")},
					Limits:   corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("1"), corev1.ResourceMemory: resource.MustParse("1Gi")},
				},
				SecurityContext: &corev1.SecurityContext{
					AllowPrivilegeEscalation: ptr.To(false), ReadOnlyRootFilesystem: ptr.To(true),
					Capabilities: &corev1.Capabilities{Drop: []corev1.Capability{"ALL"}},
				},
				VolumeMounts: []corev1.VolumeMount{
					{Name: "data", MountPath: "/data"}, {Name: "home", MountPath: "/home/minio"}, {Name: "tmp", MountPath: "/tmp"},
					{Name: "certs", MountPath: "/certs", ReadOnly: true},
				},
			}},
			Volumes: []corev1.Volume{
				scratch("data"), scratch("home"), scratch("tmp"),
				{Name: "certs", VolumeSource: corev1.VolumeSource{Secret: &corev1.SecretVolumeSource{
					SecretName: s3ServerSecret, DefaultMode: &mode,
					Items: []corev1.KeyToPath{
						{Key: "public.crt", Path: "public.crt"}, {Key: "private.key", Path: "private.key"}, {Key: "ca.crt", Path: "CAs/ca.crt"},
					},
				}}},
			},
		}},
	}})
	c.put(&corev1.Service{ObjectMeta: c.meta(s3Server), Spec: corev1.ServiceSpec{
		Selector: labels,
		Ports:    []corev1.ServicePort{{Name: "https", Port: 443, TargetPort: intstr.FromString("s3")}},
	}})
	if err := c.cluster.WaitForRollout(c.ctx, c.in.TestNamespace, s3Server, waitTimeout); err != nil {
		c.fatalf("MinIO did not become ready: %v", err)
	}
	c.forward()
	c.store()
	c.logf("MinIO serves %s, and the trace is open", c.endpoint)
}

// forward opens a port forward to the MinIO Pod that lasts the phase, and a
// client that reaches it under the Service name its certificate names.
func (c *s3Run) forward() {
	c.t.Helper()
	pods := &corev1.PodList{}
	c.check(c.cluster.Client.List(c.ctx, pods, client.InNamespace(c.in.TestNamespace),
		client.MatchingLabels{"app.kubernetes.io/name": s3Server}), "list the MinIO Pods")
	var ready *corev1.Pod
	for index := range pods.Items {
		pod := &pods.Items[index]
		if pod.DeletionTimestamp == nil && pod.Status.Phase == corev1.PodRunning {
			if ready != nil {
				c.fatalf("two MinIO Pods run, %s and %s", ready.Name, pod.Name)
			}
			ready = pod
		}
	}
	if ready == nil {
		c.fatalf("no MinIO Pod runs, of %d", len(pods.Items))
	}
	transport, upgrader, err := spdy.RoundTripperFor(c.cluster.Config)
	c.check(err, "prepare the port forward")
	url := c.cluster.Clientset.CoreV1().RESTClient().Post().Namespace(ready.Namespace).
		Resource("pods").Name(ready.Name).SubResource("portforward").URL()
	// No client timeout: the connection carries the trace for the whole
	// phase, and the wait for readiness below bounds the dial.
	dialer := spdy.NewDialer(upgrader, &http.Client{Transport: transport}, http.MethodPost, url)
	forwardCtx, cancel := context.WithCancel(c.ctx)
	readyCh := make(chan struct{})
	forwarder, err := portforward.NewOnAddressesWithContext(forwardCtx, dialer, []string{"127.0.0.1"},
		[]string{"0:9000"}, readyCh, io.Discard, io.Discard)
	if err != nil {
		cancel()
		c.fatalf("configure the port forward: %v", err)
	}
	done := make(chan struct{})
	go func() { defer close(done); _ = forwarder.ForwardPorts() }()
	c.stopForward = func() { cancel(); <-done }
	select {
	case <-readyCh:
	case <-done:
		c.fatalf("the port forward to %s stopped before it was ready", ready.Name)
	case <-time.After(30 * time.Second):
		c.fatalf("the port forward to %s was not ready within 30s", ready.Name)
	}
	ports, err := forwarder.GetPorts()
	if err != nil || len(ports) != 1 || ports[0].Local == 0 {
		c.fatalf("the port forward exposes %v: %v", ports, err)
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(c.keys.CAPEM) {
		c.fatalf("the phase's CA does not parse")
	}
	c.client = &s3fixture.Client{
		BaseURL: fmt.Sprintf("https://127.0.0.1:%d", ports[0].Local),
		HTTP: &http.Client{Timeout: 2 * time.Minute, Transport: &http.Transport{
			TLSClientConfig: &tls.Config{RootCAs: roots, ServerName: c.host, MinVersion: tls.VersionTLS12},
		}},
		Region: s3Region, AccessKeyID: s3RootUser, SecretAccessKey: c.rootSecret,
	}
}

// store creates the buckets and every object the rows read, and opens the
// trace before the first request a Pod sends.
func (c *s3Run) store() {
	c.t.Helper()
	for _, bucket := range []string{s3PrivateBucket, s3PublicBucket, s3PlainBucket} {
		c.check(c.client.CreateBucket(c.ctx, bucket), "create %s", bucket)
	}
	for _, bucket := range []string{s3PrivateBucket, s3PublicBucket} {
		c.check(c.client.EnableVersioning(c.ctx, bucket), "keep the versions of %s", bucket)
	}
	for _, bucket := range []string{s3PublicBucket, s3PlainBucket} {
		c.check(c.client.AllowAnonymousRead(c.ctx, bucket), "let anyone read %s", bucket)
	}
	var err error
	if c.trace, err = c.client.OpenTrace(c.ctx); err != nil {
		c.fatalf("open the trace: %v", err)
	}
	migration, err := s3fixture.MigrationArchive()
	c.check(err, "build the migration archive")
	zipped, err := s3fixture.SchemaZip("first")
	c.check(err, "build the zip")
	largest, err := s3fixture.SchemaZipOfSize(s3fixture.MaxObjectBytes)
	c.check(err, "build the largest object")
	tooLarge, err := s3fixture.SchemaZipOfSize(s3fixture.MaxObjectBytes + 1)
	c.check(err, "build the object past the bound")
	for _, object := range []struct {
		bucket, key string
		data        []byte
	}{
		{s3PrivateBucket, s3SchemaKey, []byte(s3fixture.Schema)},
		{s3PrivateBucket, s3BucketGrantKey, []byte(s3fixture.Schema)},
		{s3PrivateBucket, s3FetchRefusedKey, []byte(s3fixture.Schema)},
		{s3PrivateBucket, s3CAPinKey, []byte(s3fixture.Schema)},
		{s3PrivateBucket, s3WrongSecretKey, []byte(s3fixture.Schema)},
		{s3PrivateBucket, s3PolicyKey, []byte(s3fixture.Schema)},
		{s3PublicBucket, s3MigrationKey, migration},
		{s3PlainBucket, s3ZipKey, zipped},
		{s3PlainBucket, s3LargestKey, largest},
		{s3PlainBucket, s3TooLargeKey, tooLarge},
		{s3PlainBucket, s3GrownKey, largest},
	} {
		version, err := c.client.Put(c.ctx, object.bucket, object.key, object.data)
		c.check(err, "store s3://%s/%s", object.bucket, object.key)
		versioned := object.bucket != s3PlainBucket
		if versioned == (version == "") {
			c.fatalf("s3://%s/%s was given the version %q, and the bucket keeps versions=%v", object.bucket, object.key, version, versioned)
		}
		c.versions[object.bucket+"/"+object.key] = version
	}
}

// requests is every request MinIO traced since the phase opened the trace.
func (c *s3Run) requests() []s3fixture.Request {
	c.t.Helper()
	requests, err := c.trace.Requests()
	c.check(err, "read the trace")
	return requests
}

// s3SourceDocument is what one resource of the phase reads: an object, its
// digest, format and selected path, the key pair if any, and the source
// policy if any. Every source selects the phase's CA unless noCA is set.
type s3SourceDocument struct {
	bucket, key, digest, path, credential, policy string
	format                                        ptahv1alpha1.HTTPSFormat
	noCA                                          bool
}

func s3Trust() map[string]any {
	return map[string]any{"caFrom": map[string]any{"name": s3CAConfigMap, "key": "ca.pem"}}
}

func (c *s3Run) spec(source s3SourceDocument) map[string]any {
	object := map[string]any{
		"endpoint": c.endpoint, "region": s3Region, "bucket": source.bucket, "key": source.key,
		"digest": source.digest, "format": string(source.format), "path": source.path,
	}
	if !source.noCA {
		object["transport"] = s3Trust()
	}
	if source.credential != "" {
		object["authFrom"] = map[string]any{"name": source.credential}
	}
	spec := map[string]any{"s3": object}
	if source.policy != "" {
		spec["sourcePolicyFrom"] = map[string]any{"name": source.policy, "key": "policy.yaml"}
	}
	return spec
}

// pinned is what a resolution of source records, with the version the server
// gave the object, if it gave one.
func (c *s3Run) pinned(source s3SourceDocument, content string) s3Pinned {
	return s3Pinned{
		endpoint: c.endpoint, bucket: source.bucket, key: source.key, version: c.versions[source.bucket+"/"+source.key],
		digest: source.digest, path: source.path, content: content, format: source.format,
	}
}

func (c *s3Run) target(secret, key string) map[string]any {
	return map[string]any{
		"engine": "PostgreSQL", "coordinationKey": "e2e/" + key,
		"urlFrom": map[string]any{"name": secret, "key": "url"},
	}
}

func (c *s3Run) schemaDocument(name, secret, key string, source s3SourceDocument) map[string]any {
	return map[string]any{
		"apiVersion": ptahSchemaAPIVersion, "kind": "PtahSchema",
		"metadata": map[string]any{"namespace": c.in.TestNamespace, "name": name},
		"spec": map[string]any{
			"target": c.target(secret, key), "desired": c.spec(source), "interval": s3Interval,
			"policy":    map[string]any{"apply": "OnApproval"},
			"execution": map[string]any{"activeDeadlineSeconds": int64(600)},
		},
	}
}

func (c *s3Run) migrationDocument(name, secret, key string, source s3SourceDocument) map[string]any {
	return map[string]any{
		"apiVersion": ptahSchemaAPIVersion, "kind": "PtahMigration",
		"metadata": map[string]any{"namespace": c.in.TestNamespace, "name": name},
		"spec": map[string]any{
			"target": c.target(secret, key), "artifact": c.spec(source), "interval": s3Interval,
			"policy":    map[string]any{"apply": "OnApproval"},
			"execution": map[string]any{"activeDeadlineSeconds": int64(600)},
		},
	}
}

func (c *s3Run) schemaNamed(name string) *ptahv1alpha1.PtahSchema {
	c.t.Helper()
	schema := &ptahv1alpha1.PtahSchema{}
	c.check(c.get(name, schema), "read PtahSchema %s", name)
	return schema
}

// waitForSchema waits for done, and fails at once if the schema fails at or
// after generation: a failure the phase caused before it is not one. A target
// database that did not answer is the exception, which the operator retries
// (failedOnUnreachableTarget): the wait logs it and goes on, and its own bound
// fails a database that stays silent.
func (c *s3Run) waitForSchema(name string, generation int64, what string, done func(*ptahv1alpha1.PtahSchema) bool) *ptahv1alpha1.PtahSchema {
	c.t.Helper()
	var matched *ptahv1alpha1.PtahSchema
	through := unreachableTargetWait{scanner: c.scanner}
	c.wait(what, func() (bool, string) {
		schema := &ptahv1alpha1.PtahSchema{}
		if err := c.get(name, schema); err != nil {
			return false, err.Error()
		}
		if schema.Status.Phase == ptahv1alpha1.PhaseFailed && schema.Status.ObservedGeneration >= generation {
			note, retrying := through.retrying(schema, generation)
			if !retrying {
				c.fatalf("%s failed while waiting for %s; %s", name, what, failedConditions(c.scanner, schema.Status.Conditions))
			}
			if note != "" {
				c.logf("%s", note)
			}
			return false, string(schema.Status.Phase)
		}
		if done(schema) {
			matched = schema
			return true, ""
		}
		return false, string(schema.Status.Phase)
	})
	return matched
}

// waitForMigration waits for done, and fails at once if the migration fails. A
// migration whose target did not answer reads Failed only after an Apply that
// spent its approval, so it has no failure to wait through
// (failedOnUnreachableTarget).
func (c *s3Run) waitForMigration(name, what string, done func(*ptahv1alpha1.PtahMigration) bool) *ptahv1alpha1.PtahMigration {
	c.t.Helper()
	var matched *ptahv1alpha1.PtahMigration
	c.wait(what, func() (bool, string) {
		migration := &ptahv1alpha1.PtahMigration{}
		if err := c.get(name, migration); err != nil {
			return false, err.Error()
		}
		if migration.Status.Phase == ptahv1alpha1.MigrationPhaseFailed {
			c.fatalf("%s failed while waiting for %s; %s", name, what, failedConditions(c.scanner, migration.Status.Conditions))
		}
		if done(migration) {
			matched = migration
			return true, ""
		}
		return false, string(migration.Status.Phase)
	})
	return matched
}

func awaitingS3Plan(schema *ptahv1alpha1.PtahSchema) bool {
	return schema.Status.Phase == ptahv1alpha1.PhaseAwaitingApproval && schema.Status.Plan != nil && settledSchema(schema)
}

func (c *s3Run) deleteAndWait(object client.Object) {
	c.t.Helper()
	if err := c.cluster.Client.Delete(c.ctx, object, client.PropagationPolicy(metav1.DeletePropagationBackground)); err != nil &&
		!apierrors.IsNotFound(err) {
		c.fatalf("%s was not removed: %v", object.GetName(), err)
	}
	c.wait(object.GetName()+" to be removed", func() (bool, string) {
		err := c.cluster.Client.Get(c.ctx, client.ObjectKeyFromObject(object), object.DeepCopyObject().(client.Object))
		return apierrors.IsNotFound(err), "still present"
	})
}

// schemas is every schema the phase creates.
var s3Schemas = []string{
	s3Schema, s3ZipSchema, s3LargestSchema, s3CAPinSchema, s3TooLargeSchema, s3BucketGrantSchema, s3WrongSecretSchema,
	s3PolicySchema, s3FetchRefusedSchema, s3GrownSchema,
}

// s3Databases are the databases the phase makes on the data plane's server.
var s3Databases = []string{s3SchemaDatabase, s3MigrationDatabase, s3ZipDatabase, s3LargestDatabase, s3CAPinDatabase}

// reset removes what an earlier run of this phase left, by the names this
// phase alone uses, and its databases.
func (c *s3Run) reset() {
	c.t.Helper()
	objects := []client.Object{&ptahv1alpha1.PtahMigration{ObjectMeta: c.meta(s3Migration)}}
	for _, name := range s3Schemas {
		objects = append(objects, &ptahv1alpha1.PtahSchema{ObjectMeta: c.meta(name)})
	}
	for _, name := range []string{"e2e-s3-schema-v1", "e2e-s3-zip-v1", "e2e-s3-largest-v1"} {
		objects = append(objects, &ptahv1alpha1.PtahSchemaApproval{ObjectMeta: c.meta(name)})
	}
	objects = append(objects,
		&ptahv1alpha1.PtahMigrationApproval{ObjectMeta: c.meta("e2e-s3-migration-v1")},
		&corev1.ConfigMap{ObjectMeta: c.meta(s3BucketPolicy)},
		// The fetch rows' database Secrets have to be missing when their
		// schemas are created.
		&corev1.Secret{ObjectMeta: c.meta(s3FetchRefusedSecret)},
		&corev1.Secret{ObjectMeta: c.meta(s3GrownSecret)},
		&corev1.Secret{ObjectMeta: c.meta(s3FetchRefusedKeys)},
	)
	for _, object := range objects {
		c.deleteAndWait(object)
	}
	for _, database := range s3Databases {
		_, err := serverSQL(c.ctx, c.cluster, c.in.TestNamespace, c.engine, "DROP DATABASE IF EXISTS "+database+" WITH (FORCE)")
		c.check(err, "drop database %s", database)
	}
}

func (c *s3Run) createDatabase(database, secret string) {
	c.t.Helper()
	_, err := serverSQL(c.ctx, c.cluster, c.in.TestNamespace, c.engine, "CREATE DATABASE "+database)
	c.check(err, "create database %s", database)
	c.put(&corev1.Secret{ObjectMeta: c.meta(secret), Data: map[string][]byte{
		"url": []byte(c.engine.databaseURL(c.in.TestNamespace, migrationDatabaseUser, c.password, database)),
	}})
}

func (c *s3Run) query(database, statement string) string {
	output, _ := databaseSQL(c.ctx, c.cluster, c.in.TestNamespace, c.engine, database, statement)
	return trimmedSQL(output)
}

func (c *s3Run) jobsOf(label, name string) []batchv1.Job {
	c.t.Helper()
	jobs := &batchv1.JobList{}
	c.check(c.cluster.Client.List(c.ctx, jobs, client.InNamespace(c.in.TestNamespace), client.MatchingLabels{label: name}),
		"list the Jobs of %s", name)
	return jobs.Items
}

// assertS3Jobs holds every operation Job of a resource that still exists to
// its S3 shape, reading the version the resolution recorded, and refuses a
// Verify Job: an S3 source has no verification policy. It needs a Job of
// each operation named in want, so a list that came back empty proves
// nothing.
func (c *s3Run) assertS3Jobs(label, name string, signed bool, want s3Pinned, operations ...string) {
	c.t.Helper()
	seen := map[string]int{}
	jobs := c.jobsOf(label, name)
	for index := range jobs {
		job := &jobs[index]
		operation := job.Labels[labelOperation]
		switch operation {
		case "verify":
			c.fatalf("%s ran a Verify Job %s, and an S3 source has none", name, job.Name)
		case "resolve":
			c.check(s3ResolveJob(job), "Job %s", job.Name)
		case "observe", "plan", "history", "apply":
			if operation == "apply" && label == labelSchema {
				continue
			}
			c.check(s3FetchJob(job, signed, want.digest, want.version), "Job %s", job.Name)
		}
		seen[operation]++
	}
	for _, operation := range operations {
		if seen[operation] == 0 {
			c.fatalf("%s has no %s Job to examine; it has %v", name, operation, seen)
		}
	}
}

// approve approves the schema's current plan after holding it to the S3
// source and content the row expects.
func (c *s3Run) approve(approval string, schema *ptahv1alpha1.PtahSchema, want s3Pinned) {
	c.t.Helper()
	plan := &ptahv1alpha1.PtahSchemaPlan{}
	c.check(c.get(schema.Status.Plan.Name, plan), "read plan %s", schema.Status.Plan.Name)
	c.check(s3PlanBound(plan.Spec.ContractVersion, plan.Spec.ArtifactDigest, string(plan.Spec.VerificationPolicyUID), plan.Spec.Source, want),
		"plan %s", plan.Name)
	c.check(c.create(approvalDocument(c.in.TestNamespace, approval, schema.Name, string(schema.UID),
		plan.Name, string(plan.UID), plan.Spec.Fingerprint)), "approve plan %s", plan.Name)
}

// planSchema creates a schema into a database of its own, waits for its
// first plan, and holds the resolution to the object and the content.
func (c *s3Run) planSchema(name, secret, database string, source s3SourceDocument, want s3Pinned) *ptahv1alpha1.PtahSchema {
	c.t.Helper()
	c.createDatabase(database, secret)
	c.check(c.create(c.schemaDocument(name, secret, database, source)), "create PtahSchema %s", name)
	planned := c.waitForSchema(name, 1, "the first plan of "+name, awaitingS3Plan)
	c.check(s3ResolvedTo(planned.Status.Source.S3, want), "the source of %s", name)
	c.check(s3ObjectVerified(planned.Status.Conditions, want), "%s", name)
	if planned.Status.Source.Git != nil || planned.Status.Source.HTTPS != nil || planned.Status.Source.Snapshot != nil ||
		planned.Status.Source.Digest != "" {
		c.fatalf("%s records another kind of source beside the object: %+v", name, planned.Status.Source)
	}
	return planned
}

func (c *s3Run) tableCount(database, table string) string {
	return c.query(database, "SELECT count(*) FROM information_schema.tables WHERE table_name='"+table+"'")
}

// schemaFromAPrivateBucket applies a schema file from a bucket that keeps
// versions, read with a key pair whose Secret grants the endpoint, the
// bucket and the CA. The Resolve records the version it read. While the plan
// waits for review the phase writes another schema over the key; the plan is
// approved and applies, and the Observe after it reads the recorded version,
// which still gives the pinned digest, so the schema settles in sync with
// the table the first version declares and none of the second's.
func (c *s3Run) schemaFromAPrivateBucket() {
	c.t.Helper()
	c.reset()
	source := s3SourceDocument{
		bucket: s3PrivateBucket, key: s3SchemaKey, digest: s3fixture.Digest([]byte(s3fixture.Schema)),
		format: ptahv1alpha1.HTTPSFormatFile, path: s3fixture.SchemaFile, credential: s3PrivateKeys,
	}
	content, err := s3fixture.SchemaContent()
	c.check(err, "digest the schema")
	want := c.pinned(source, content)
	planned := c.planSchema(s3Schema, s3SchemaSecret, s3SchemaDatabase, source, want)
	rewritten, err := c.client.Put(c.ctx, s3PrivateBucket, s3SchemaKey, []byte(s3fixture.SchemaRewritten))
	c.check(err, "write over %s", s3SchemaKey)
	if rewritten == "" || rewritten == want.version {
		c.fatalf("the write over %s was given the version %q, and the first was %q", s3SchemaKey, rewritten, want.version)
	}
	c.approve("e2e-s3-schema-v1", planned, want)
	applied := c.waitForSchema(s3Schema, 1, "the plan of "+s3Schema+" to apply", inSyncSchema)
	c.check(s3ResolvedTo(applied.Status.Source.S3, want), "the source of %s after the write", s3Schema)
	if first, second := c.tableCount(s3SchemaDatabase, "e2e_s3_items"), c.tableCount(s3SchemaDatabase, "e2e_s3_rewritten"); first != "1" || second != "0" {
		c.fatalf("the applied plan left %q e2e_s3_items and %q e2e_s3_rewritten tables, want 1 and 0", first, second)
	}
	c.assertS3Jobs(labelSchema, s3Schema, true, want, "resolve", "observe", "plan")
	c.check(s3ReadTheVersionAfterTheWrite(c.requests(), c.host, "/"+s3PrivateBucket+"/"+s3SchemaKey, want.version, true), "the trace")
	c.logf("PASS a schema file from a private bucket, read with a granted key pair, applied version %s although %s was written over it in review",
		want.version, rewritten)
}

// migrationFromAPublicBucket applies a migration directory from a gzip tar in
// a public bucket that keeps versions, read unsigned. An archive with a third
// migration is written over the key while the plan waits for review; the
// Apply and the history read after it read the recorded version, so the
// history holds the first archive's two migrations and not the third.
func (c *s3Run) migrationFromAPublicBucket() {
	c.t.Helper()
	archive, err := s3fixture.MigrationArchive()
	c.check(err, "build the migration archive")
	source := s3SourceDocument{
		bucket: s3PublicBucket, key: s3MigrationKey, digest: s3fixture.Digest(archive),
		format: ptahv1alpha1.HTTPSFormatTarGzip, path: s3fixture.MigrationPath,
	}
	content, err := s3fixture.MigrationContent()
	c.check(err, "digest the migration directory")
	want := c.pinned(source, content)
	c.createDatabase(s3MigrationDatabase, s3MigrationSecret)
	c.check(c.create(c.migrationDocument(s3Migration, s3MigrationSecret, s3MigrationDatabase, source)), "create PtahMigration %s", s3Migration)
	planned := c.waitForMigration(s3Migration, "the migration plan", func(migration *ptahv1alpha1.PtahMigration) bool {
		return migration.Status.Phase == ptahv1alpha1.MigrationPhaseAwaitingApproval && migration.Status.Plan != nil &&
			settledMigration(migration)
	})
	if planned.Status.Artifact == nil {
		c.fatalf("the migration records no source")
	}
	c.check(s3BindingResolvedTo(planned.Status.Artifact.S3, want), "the migration's source")
	if artifact := planned.Status.Artifact; artifact.Git != nil || artifact.HTTPS != nil || artifact.Snapshot != nil || artifact.Digest != "" {
		c.fatalf("the migration records another kind of source beside the object: %+v", artifact)
	}
	plan := &ptahv1alpha1.PtahMigrationPlan{}
	c.check(c.get(planned.Status.Plan.Name, plan), "read plan %s", planned.Status.Plan.Name)
	c.check(s3PlanBound(plan.Spec.ContractVersion, plan.Spec.ArtifactDigest, string(plan.Spec.VerificationPolicyUID), plan.Spec.Source, want),
		"plan %s", plan.Name)
	rewrittenArchive, err := s3fixture.MigrationArchiveRewritten()
	c.check(err, "build the rewritten archive")
	rewritten, err := c.client.Put(c.ctx, s3PublicBucket, s3MigrationKey, rewrittenArchive)
	c.check(err, "write over %s", s3MigrationKey)
	if rewritten == "" || rewritten == want.version {
		c.fatalf("the write over %s was given the version %q, and the first was %q", s3MigrationKey, rewritten, want.version)
	}
	c.check(c.create(migrationApprovalDocument(c.in.TestNamespace, "e2e-s3-migration-v1", s3Migration,
		string(planned.UID), plan.Name, string(plan.UID), plan.Spec.Fingerprint)), "approve plan %s", plan.Name)
	c.waitForMigration(s3Migration, "the migration plan to apply", func(migration *ptahv1alpha1.PtahMigration) bool {
		return migration.Status.Phase == ptahv1alpha1.MigrationPhaseInSync && settledMigration(migration)
	})
	if applied := c.query(s3MigrationDatabase, "SELECT count(*) FROM schema_migrations WHERE state='applied'"); applied != "2" {
		c.fatalf("the history holds %q applied migrations, want the first archive's two", applied)
	}
	for column, want := range map[string]string{"sku": "1", "rewritten": "0"} {
		if count := c.query(s3MigrationDatabase,
			"SELECT count(*) FROM information_schema.columns WHERE table_name='e2e_s3_parts' AND column_name='"+column+"'"); count != want {
			c.fatalf("the applied sequence left %q %s columns on e2e_s3_parts, want %s", count, column, want)
		}
	}
	c.assertS3Jobs(labelMigration, s3Migration, false, want, "resolve", "history", "apply")
	c.check(s3ReadTheVersionAfterTheWrite(c.requests(), c.host, "/"+s3PublicBucket+"/"+s3MigrationKey, want.version, false), "the trace")
	c.logf("PASS a migration directory from a public bucket, read unsigned, applied both migrations of version %s although %s was written over it in review",
		want.version, rewritten)
}

// zipSource is the plain bucket's zip, pinned to digest.
func (c *s3Run) zipSource(digest string) s3SourceDocument {
	return s3SourceDocument{
		bucket: s3PlainBucket, key: s3ZipKey, digest: digest, format: ptahv1alpha1.HTTPSFormatZip, path: s3fixture.SchemaInZip,
	}
}

// overwrittenWithoutVersions applies a schema from a zip in a bucket that
// keeps no versions, so the Resolve records none. A zip with the same
// selected file in other bytes is written over the key, and the Resolve the
// next edit causes is refused naming the digest the server gave and the one
// the spec pins, while the schema keeps what it applied. Once the spec names
// the new digest the schema settles on the plan it had applied: the plan
// binds the content, not the object.
func (c *s3Run) overwrittenWithoutVersions() {
	c.t.Helper()
	first, err := s3fixture.SchemaZip("first")
	c.check(err, "build the zip")
	again, err := s3fixture.SchemaZip("again")
	c.check(err, "build the zip written over it")
	content, err := s3fixture.SchemaContent()
	c.check(err, "digest the schema")
	source := c.zipSource(s3fixture.Digest(first))
	want := c.pinned(source, content)
	if want.version != "" {
		c.fatalf("the plain bucket gave %s the version %q", s3ZipKey, want.version)
	}
	planned := c.planSchema(s3ZipSchema, s3ZipSecret, s3ZipDatabase, source, want)
	c.approve("e2e-s3-zip-v1", planned, want)
	before := c.waitForSchema(s3ZipSchema, 1, "the plan of "+s3ZipSchema+" to apply", inSyncSchema)

	_, err = c.client.Put(c.ctx, s3PlainBucket, s3ZipKey, again)
	c.check(err, "write over %s", s3ZipKey)
	after, refusal := c.refusedAt(s3ZipSchema, c.resolveNow(s3ZipSchema, "59m"), func(message string) error {
		return s3ObjectRefused(message, s3fixture.Digest(again), s3fixture.Digest(first))
	})
	if after.Status.Applied == nil || before.Status.Applied == nil || after.Status.Applied.PlanRef != before.Status.Applied.PlanRef {
		c.fatalf("the refused schema's applied record moved from %+v to %+v", before.Status.Applied, after.Status.Applied)
	}
	c.check(s3ResolvedTo(after.Status.Source.S3, want), "the refused schema's source")

	generation := c.pinDigest(s3ZipSchema, s3fixture.Digest(again))
	kept := c.waitForSchema(s3ZipSchema, generation, "the object written over the key to be resolved and the schema to settle",
		func(schema *ptahv1alpha1.PtahSchema) bool {
			return schema.Status.ObservedGeneration >= generation && schema.Status.Source.S3 != nil &&
				schema.Status.Source.S3.Digest == s3fixture.Digest(again) && inSyncSchema(schema)
		})
	pinnedAgain := c.pinned(c.zipSource(s3fixture.Digest(again)), content)
	c.check(s3ResolvedTo(kept.Status.Source.S3, pinnedAgain), "the schema's source after the new digest")
	c.check(s3ObjectVerified(kept.Status.Conditions, pinnedAgain), "%s", s3ZipSchema)
	if kept.Status.Applied == nil || kept.Status.Applied.PlanRef != before.Status.Applied.PlanRef {
		c.fatalf("the new digest moved the applied record from %+v to %+v", before.Status.Applied, kept.Status.Applied)
	}
	c.logf("PASS an object written over a key that keeps no versions was refused naming both digests, and once pinned still records %s as applied: %s",
		kept.Status.Applied.PlanRef.Name, refusal)
}

// resolveNow edits a schema's interval, which the controller answers with a
// Resolve: the edit moves the generation, which it returns.
func (c *s3Run) resolveNow(name, interval string) int64 {
	c.t.Helper()
	patch := client.RawPatch(types.MergePatchType, []byte(`{"spec":{"interval":"`+interval+`"}}`))
	schema := &ptahv1alpha1.PtahSchema{ObjectMeta: c.meta(name)}
	c.check(c.cluster.Client.Patch(c.ctx, schema, patch, client.FieldOwner(harness.FieldOwner)), "set the interval of %s", name)
	return schema.Generation
}

// patchSource merges object into a schema's spec.desired.s3, and returns
// the generation the edit made.
func (c *s3Run) patchSource(name string, object map[string]any) int64 {
	c.t.Helper()
	body, err := json.Marshal(map[string]any{"spec": map[string]any{"desired": map[string]any{"s3": object}}})
	c.check(err, "encode the source")
	schema := &ptahv1alpha1.PtahSchema{ObjectMeta: c.meta(name)}
	c.check(c.cluster.Client.Patch(c.ctx, schema, client.RawPatch(types.MergePatchType, body), client.FieldOwner(harness.FieldOwner)),
		"edit the source of %s", name)
	return schema.Generation
}

func (c *s3Run) pinDigest(name, digest string) int64 {
	return c.patchSource(name, map[string]any{"digest": digest})
}

// refusedAt waits until the edit that made generation is refused with a
// message refused accepts (s3RefusedAt), and returns the schema that said so
// and the message, scanned.
func (c *s3Run) refusedAt(name string, generation int64, refused func(string) error) (*ptahv1alpha1.PtahSchema, string) {
	c.t.Helper()
	return c.refusedWith(name, generation, ptahv1alpha1.ReasonOperationFailed, refused)
}

// refusedWith is refusedAt for a refusal under reason. It prints the status
// the wait matched, which is the reading the predicate tests hold
// s3RefusedAt to.
func (c *s3Run) refusedWith(name string, generation int64, reason ptahv1alpha1.ConditionReason,
	refused func(string) error) (*ptahv1alpha1.PtahSchema, string) {
	c.t.Helper()
	var matched *ptahv1alpha1.PtahSchema
	at := strconv.FormatInt(generation, 10)
	c.wait(name+" to be refused at generation "+at, func() (bool, string) {
		schema := c.schemaNamed(name)
		if err := s3RefusedAt(schema.Status.Conditions, generation, reason, refused); err != nil {
			return false, err.Error()
		}
		matched = schema
		return true, ""
	})
	c.printReading(name+" refused at generation "+at, matched.Status)
	return matched, c.scanned(meta.FindStatusCondition(matched.Status.Conditions, ptahv1alpha1.ConditionReconciliationFailed).Message)
}

// onlyResolved holds a schema whose source was refused to having resolved
// nothing, planned nothing and run nothing but Resolve Jobs, of which one at
// least is left to examine.
func (c *s3Run) onlyResolved(name string) *ptahv1alpha1.PtahSchema {
	c.t.Helper()
	schema := c.schemaNamed(name)
	if schema.Status.Source.S3 != nil || schema.Status.Plan != nil {
		c.fatalf("refused %s still resolved %+v or planned %+v", name, schema.Status.Source.S3, schema.Status.Plan)
	}
	resolves := 0
	for _, job := range c.jobsOf(labelSchema, name) {
		if operation := job.Labels[labelOperation]; operation != "resolve" {
			c.fatalf("refused %s ran a %s Job", name, operation)
		}
		c.check(s3ResolveJob(&job), "Job %s", job.Name)
		resolves++
	}
	if resolves == 0 {
		c.fatalf("no Resolve Job of %s is left to examine", name)
	}
	return schema
}

// largestObject applies a schema from a zip of exactly the 64 MiB an object
// may hold, read under the phase's CA, so the fetch step's work volume holds
// the object beside the CA's copy. An object one byte larger is refused at a
// Resolve naming the bound; and written over a key after its Resolve, it is
// refused at the Observe's fetch, where the status names only the step and
// the step's own message is the runner's refusal of the size, not a write
// that found no space.
func (c *s3Run) largestObject() {
	c.t.Helper()
	largest, err := s3fixture.SchemaZipOfSize(s3fixture.MaxObjectBytes)
	c.check(err, "build the largest object")
	tooLarge, err := s3fixture.SchemaZipOfSize(s3fixture.MaxObjectBytes + 1)
	c.check(err, "build the object past the bound")
	content, err := s3fixture.SchemaContent()
	c.check(err, "digest the schema")
	source := s3SourceDocument{
		bucket: s3PlainBucket, key: s3LargestKey, digest: s3fixture.Digest(largest), format: ptahv1alpha1.HTTPSFormatZip, path: s3fixture.SchemaInZip,
	}
	want := c.pinned(source, content)
	planned := c.planSchema(s3LargestSchema, s3LargestSecret, s3LargestDatabase, source, want)
	c.approve("e2e-s3-largest-v1", planned, want)
	c.waitForSchema(s3LargestSchema, 1, "the plan of "+s3LargestSchema+" to apply", inSyncSchema)
	c.assertS3Jobs(labelSchema, s3LargestSchema, false, want, "resolve", "observe", "plan")
	c.logf("PASS a schema from an object of exactly %d bytes applied", s3fixture.MaxObjectBytes)

	past := source
	past.key, past.digest = s3TooLargeKey, s3fixture.Digest(tooLarge)
	c.check(c.create(c.schemaDocument(s3TooLargeSchema, s3SchemaSecret, s3RefusedKey, past)), "create PtahSchema %s", s3TooLargeSchema)
	_, refusal := c.refusedAt(s3TooLargeSchema, 1, s3TooLarge)
	c.deleteAndWait(c.onlyResolved(s3TooLargeSchema))
	c.logf("PASS an object of %d bytes was refused at its Resolve: %s", s3fixture.MaxObjectBytes+1, refusal)

	c.grownAtFetch(source, largest, tooLarge)
}

// grownAtFetch has an object of the bound resolved, and an object one byte
// larger written over its key while the kubelet holds the Observe that
// follows for a database Secret that does not exist yet. Once the Secret
// exists the fetch step reads the key, which holds no version, finds it past
// the bound and exits.
func (c *s3Run) grownAtFetch(largest s3SourceDocument, largestBytes, tooLarge []byte) {
	c.t.Helper()
	if _, err := c.client.Put(c.ctx, s3PlainBucket, s3GrownKey, largestBytes); err != nil {
		c.fatalf("store %s again: %v", s3GrownKey, err)
	}
	source := largest
	source.key = s3GrownKey
	c.check(c.create(c.schemaDocument(s3GrownSchema, s3GrownSecret, s3GrownRealm, source)), "create PtahSchema %s", s3GrownSchema)
	missing := `secret "` + s3GrownSecret + `" not found`
	var held *ptahv1alpha1.PtahSchema
	c.wait(s3GrownSchema+" to resolve and hold its Observe for the database Secret", func() (bool, string) {
		schema := c.schemaNamed(s3GrownSchema)
		if err := heldBeforeFetch(schema, missing); err != nil {
			return false, err.Error()
		}
		held = schema
		return true, ""
	})
	_, err := c.client.Put(c.ctx, s3PlainBucket, s3GrownKey, tooLarge)
	c.check(err, "write the object past the bound over %s", s3GrownKey)
	c.put(&corev1.Secret{ObjectMeta: c.meta(s3GrownSecret), Data: map[string][]byte{
		"url": []byte(c.engine.databaseURL(c.in.TestNamespace, migrationDatabaseUser, c.password, s3GrownRealm)),
	}})

	job := held.Status.ActiveOperation.JobName
	var terminated *corev1.ContainerStateTerminated
	c.wait("the fetch step of "+job+" to end", func() (bool, string) {
		pods := &corev1.PodList{}
		if err := c.cluster.Client.List(c.ctx, pods, client.InNamespace(c.in.TestNamespace),
			client.MatchingLabels{batchv1.JobNameLabel: job}); err != nil {
			return false, err.Error()
		}
		for index := range pods.Items {
			if state := s3FetchTerminated(&pods.Items[index]); state != nil {
				terminated = state
				return true, ""
			}
		}
		return false, fmt.Sprintf("%d Pods, none with an ended fetch step", len(pods.Items))
	})
	c.printReading("grown fetch step", terminated)
	c.check(s3FetchRefusedForSize(terminated), "the fetch step of %s", job)
	var refused *ptahv1alpha1.PtahSchema
	c.wait(s3GrownSchema+" to be refused at its Observe's fetch", func() (bool, string) {
		schema := c.schemaNamed(s3GrownSchema)
		if err := s3StepExited(schema, held.Generation); err != nil {
			return false, err.Error()
		}
		refused = schema
		return true, ""
	})
	c.printReading("grown schema", refused.Status)
	if refused.Status.Plan != nil {
		c.fatalf("%s planned %+v although its fetch refused the object", s3GrownSchema, refused.Status.Plan)
	}
	message := meta.FindStatusCondition(refused.Status.Conditions, ptahv1alpha1.ConditionReconciliationFailed).Message
	c.deleteAndWait(refused)
	c.deleteAndWait(&corev1.Secret{ObjectMeta: c.meta(s3GrownSecret)})
	c.logf("PASS an object past the bound written over a resolved key was refused at the Observe's fetch (%s), "+
		"whose step said: %s", message, c.scanned(strings.TrimSpace(terminated.Message)))
}

// credentialRefused names three key pairs a Resolve or a fetch refuses
// before any request is sent: one granted for another bucket, one granted
// for another endpoint after its Resolve was allowed it, and one whose Secret
// pins the CA under a source that selects none. Each refusal clears once its
// cause does, and the trace then shows the request the refusal withheld.
func (c *s3Run) credentialRefused() {
	c.t.Helper()
	c.bucketGrantRefused()
	c.endpointGrantRefusedAtFetch()
	c.caPinWithoutTheCA()
}

func (c *s3Run) privateSchemaSource(key, credential string) s3SourceDocument {
	return s3SourceDocument{
		bucket: s3PrivateBucket, key: key, digest: s3fixture.Digest([]byte(s3fixture.Schema)),
		format: ptahv1alpha1.HTTPSFormatFile, path: s3fixture.SchemaFile, credential: credential,
	}
}

// bucketGrantRefused names a key pair granted for another bucket. The Resolve
// refuses it before it sends a request, so the trace holds none for the key
// only this row names. Once the schema names the key pair granted for its
// bucket it resolves, and the trace holds the signed request for that key,
// which is what makes the earlier silence a refusal.
func (c *s3Run) bucketGrantRefused() {
	c.t.Helper()
	source := c.privateSchemaSource(s3BucketGrantKey, s3OtherBucketKeys)
	path := "/" + s3PrivateBucket + "/" + s3BucketGrantKey
	c.check(c.create(c.schemaDocument(s3BucketGrantSchema, s3SchemaSecret, s3RefusedKey, source)), "create PtahSchema %s", s3BucketGrantSchema)
	_, refusal := c.refusedAt(s3BucketGrantSchema, 1, s3AccessRefusal(s3BucketGrantRefusal))
	c.onlyResolved(s3BucketGrantSchema)
	c.check(s3NoReadFor(c.requests(), c.host, path), "the trace")

	generation := c.patchSource(s3BucketGrantSchema, map[string]any{"authFrom": map[string]any{"name": s3PrivateKeys}})
	content, err := s3fixture.SchemaContent()
	c.check(err, "digest the schema")
	var resolved *ptahv1alpha1.PtahSchema
	c.wait(s3BucketGrantSchema+" to resolve with the key pair granted for its bucket", func() (bool, string) {
		schema := c.schemaNamed(s3BucketGrantSchema)
		if schema.Status.Source.S3 != nil && schema.Status.ObservedGeneration >= generation {
			resolved = schema
			return true, ""
		}
		if failedAt(schema, generation) {
			c.fatalf("%s was refused with the granted key pair; %s", s3BucketGrantSchema, failedConditions(c.scanner, schema.Status.Conditions))
		}
		return false, string(schema.Status.Phase)
	})
	source.credential = s3PrivateKeys
	c.check(s3ResolvedTo(resolved.Status.Source.S3, c.pinned(source, content)), "the source of %s", s3BucketGrantSchema)
	c.check(s3SignedReadAnswered(c.requests(), c.host, path, http.StatusOK), "the trace")
	c.deleteAndWait(resolved)
	c.logf("PASS a key pair granted for another bucket was refused before any request, and the granted one read the key: %s", refusal)
}

// endpointGrantRefusedAtFetch has the key pair's owner grant it for another
// endpoint after a Resolve was allowed it, so the refusal comes from the
// fetch-s3-source step of the Observe that follows. The kubelet holds that
// Observe's Pod for a database Secret that does not exist yet; the grant
// moves while it holds, and the Secret is created after. The step refuses
// with the runner's words, which the schema's ReconciliationFailed carries
// after naming the step; the trace holds the Resolve's request for the key
// and nothing after it. A Resolve the next edit causes refuses the same
// grant in the same words.
func (c *s3Run) endpointGrantRefusedAtFetch() {
	c.t.Helper()
	source := c.privateSchemaSource(s3FetchRefusedKey, s3FetchRefusedKeys)
	path := "/" + s3PrivateBucket + "/" + s3FetchRefusedKey
	resolveRefusal := s3AccessRefused + s3HostGrantRefusal
	c.put(c.keyPair(s3FetchRefusedKeys, c.host, s3PrivateBucket, c.rootSecret))
	c.check(c.create(c.schemaDocument(s3FetchRefusedSchema, s3FetchRefusedSecret, s3FetchRefusedRealm, source)),
		"create PtahSchema %s", s3FetchRefusedSchema)
	missing := `secret "` + s3FetchRefusedSecret + `" not found`
	var held *ptahv1alpha1.PtahSchema
	c.wait(s3FetchRefusedSchema+" to resolve and hold its Observe for the database Secret", func() (bool, string) {
		schema := c.schemaNamed(s3FetchRefusedSchema)
		if err := heldBeforeFetch(schema, missing); err != nil {
			return false, err.Error()
		}
		held = schema
		return true, ""
	})
	resolved := len(s3Reads(c.requests(), c.host, path))
	if resolved == 0 {
		c.fatalf("the trace holds no request for %s, so the Resolve of %s read nothing the trace names", path, s3FetchRefusedSchema)
	}
	c.put(c.keyPair(s3FetchRefusedKeys, s3ElsewhereHost, s3PrivateBucket, c.rootSecret))
	c.put(&corev1.Secret{ObjectMeta: c.meta(s3FetchRefusedSecret), Data: map[string][]byte{
		"url": []byte(c.engine.databaseURL(c.in.TestNamespace, migrationDatabaseUser, c.password, s3FetchRefusedRealm)),
	}})
	var refused *ptahv1alpha1.PtahSchema
	c.wait(s3FetchRefusedSchema+" to be refused at its Observe's fetch in the Resolve's words", func() (bool, string) {
		schema := c.schemaNamed(s3FetchRefusedSchema)
		if err := refusedAtFetch(schema, held.Generation, s3FetchInit, resolveRefusal); err != nil {
			// Nothing else fails this generation: its Resolve passed, and
			// the held Pod is not a failure. Any other failure is the
			// verdict, and waiting would only hide it.
			if failedAt(schema, held.Generation) {
				c.fatalf("%s failed otherwise: %s", s3FetchRefusedSchema, c.scanned(err.Error()))
			}
			return false, err.Error()
		}
		refused = schema
		return true, ""
	})
	c.printReading("fetch-refused schema", refused.Status)
	if refused.Status.Plan != nil {
		c.fatalf("%s planned %+v although its fetch refused the key pair", s3FetchRefusedSchema, refused.Status.Plan)
	}
	if after := len(s3Reads(c.requests(), c.host, path)); after != resolved {
		c.fatalf("the trace holds %d requests for %s after the refusal, and %d before it", after, path, resolved)
	}
	message := meta.FindStatusCondition(refused.Status.Conditions, ptahv1alpha1.ConditionReconciliationFailed).Message
	_, again := c.refusedAt(s3FetchRefusedSchema, c.resolveNow(s3FetchRefusedSchema, "59m"), func(message string) error {
		if message != resolveRefusal {
			return fmt.Errorf("%q is not the Resolve's %q", message, resolveRefusal)
		}
		return nil
	})
	c.deleteAndWait(refused)
	c.deleteAndWait(&corev1.Secret{ObjectMeta: c.meta(s3FetchRefusedKeys)})
	c.deleteAndWait(&corev1.Secret{ObjectMeta: c.meta(s3FetchRefusedSecret)})
	c.logf("PASS a key pair granted for another endpoint after its Resolve was refused at the Observe's fetch with no request sent (%s), "+
		"and by the next Resolve in the same words (%s)", c.scanned(message), again)
}

// caPinWithoutTheCA names a key pair whose Secret pins caSHA256 from a source
// that selects no CA. The Resolve refuses it before any request, so the trace
// holds none for the key only this row names; once the source selects the
// CA the schema resolves and plans, and the trace holds the signed request.
// The server's certificate chains to the phase's CA alone, so a request
// under the system roots would fail its handshake before MinIO traced it; the
// message is what says the runner refused it.
func (c *s3Run) caPinWithoutTheCA() {
	c.t.Helper()
	c.createDatabase(s3CAPinDatabase, s3CAPinSecret)
	source := c.privateSchemaSource(s3CAPinKey, s3CAPinKeys)
	source.noCA = true
	path := "/" + s3PrivateBucket + "/" + s3CAPinKey
	c.check(c.create(c.schemaDocument(s3CAPinSchema, s3CAPinSecret, s3CAPinDatabase, source)), "create PtahSchema %s", s3CAPinSchema)
	_, refusal := c.refusedAt(s3CAPinSchema, 1, s3AccessRefusal(s3CAPinRefusal))
	c.onlyResolved(s3CAPinSchema)
	before := c.requests()
	c.check(s3NoReadFor(before, c.host, path), "the trace")

	generation := c.patchSource(s3CAPinSchema, map[string]any{"transport": s3Trust()})
	content, err := s3fixture.SchemaContent()
	c.check(err, "digest the schema")
	recovered := c.waitForSchema(s3CAPinSchema, generation, "the first plan of "+s3CAPinSchema+" once it selects the CA",
		func(schema *ptahv1alpha1.PtahSchema) bool {
			return schema.Status.ObservedGeneration == generation && awaitingS3Plan(schema)
		})
	c.printReading("recovered CA pin schema", recovered.Status)
	c.check(s3RefusalCleared(recovered.Status.Conditions, generation, s3CAPinRefusal), "%s", s3CAPinSchema)
	source.noCA = false
	want := c.pinned(source, content)
	c.check(s3ResolvedTo(recovered.Status.Source.S3, want), "the source of %s", s3CAPinSchema)
	c.check(s3ObjectVerified(recovered.Status.Conditions, want), "%s", s3CAPinSchema)
	c.assertS3Jobs(labelSchema, s3CAPinSchema, true, want, "resolve", "observe", "plan")
	c.check(s3SignedReadAnswered(c.requests(), c.host, path, http.StatusOK), "the trace")
	c.deleteAndWait(recovered)
	c.logf("PASS a key pair whose Secret pins caSHA256 was refused before any request under a source that selects no CA, "+
		"with no request in %d traced, and planned once the source selected it: %s", len(before), refusal)
}

// endpointRefused names a key pair whose secret key MinIO does not hold. The
// Resolve sends the signed request, MinIO refuses it, and the schema says so
// with MinIO's error code, redacted of the secret key it was signed with.
func (c *s3Run) endpointRefused() {
	c.t.Helper()
	source := c.privateSchemaSource(s3WrongSecretKey, s3WrongSecretKeys)
	path := "/" + s3PrivateBucket + "/" + s3WrongSecretKey
	c.check(c.create(c.schemaDocument(s3WrongSecretSchema, s3SchemaSecret, s3RefusedKey, source)), "create PtahSchema %s", s3WrongSecretSchema)
	_, refusal := c.refusedAt(s3WrongSecretSchema, 1, s3EndpointRefused("403 Forbidden", s3SignatureRefusal))
	schema := c.onlyResolved(s3WrongSecretSchema)
	reading, err := json.Marshal(schema)
	c.check(err, "encode %s", s3WrongSecretSchema)
	if !c.scanner.ready() || c.scanner.leaks(reading) {
		c.fatalf("%s could not be scanned, or holds a protected credential", s3WrongSecretSchema)
	}
	c.check(s3SignedReadAnswered(c.requests(), c.host, path, http.StatusForbidden), "the trace")
	c.deleteAndWait(schema)
	c.logf("PASS a key pair MinIO does not hold was refused by MinIO at the Resolve: %s", refusal)
}

// sourcePolicy names a source policy whose bucket list names the private
// bucket on another endpoint only. It refuses the source before any Job is
// made, so the trace holds no request for the key only this row names.
func (c *s3Run) sourcePolicy() {
	c.t.Helper()
	immutable := true
	c.check(c.cluster.Client.Create(c.ctx, &corev1.ConfigMap{
		ObjectMeta: c.meta(s3BucketPolicy), Immutable: &immutable,
		Data: map[string]string{"policy.yaml": "allowedS3Buckets:\n  - " + s3ElsewhereHost + "/" + s3PrivateBucket + "\n"},
	}, client.FieldOwner(harness.FieldOwner)), "create source policy %s", s3BucketPolicy)
	source := c.privateSchemaSource(s3PolicyKey, s3PrivateKeys)
	source.policy = s3BucketPolicy
	c.check(c.create(c.schemaDocument(s3PolicySchema, s3SchemaSecret, s3RefusedKey, source)), "create PtahSchema %s", s3PolicySchema)
	schema, refusal := c.refusedWith(s3PolicySchema, 1, ptahv1alpha1.ReasonConfigurationError,
		says("allowedS3Buckets does not name "+c.host+"/"+s3PrivateBucket))
	if schema.Status.Source.S3 != nil || schema.Status.Plan != nil {
		c.fatalf("the refused %s resolved %+v or planned %+v", s3PolicySchema, schema.Status.Source.S3, schema.Status.Plan)
	}
	if jobs := c.jobsOf(labelSchema, s3PolicySchema); len(jobs) != 0 {
		c.fatalf("a bucket the policy refuses got %d Jobs, the first %s", len(jobs), jobs[0].Name)
	}
	c.check(s3NoReadFor(c.requests(), c.host, "/"+s3PrivateBucket+"/"+s3PolicyKey), "the trace")
	c.deleteAndWait(schema)
	c.logf("PASS a source policy refused a bucket it does not name before any Job: %s", refusal)
}

// printReading prints a status a wait matched, so a run's log holds the
// document a predicate test can read. It is scanned like every other document
// the phase prints, and withheld on a match.
func (c *s3Run) printReading(name string, status any) {
	c.t.Helper()
	reading, err := json.Marshal(map[string]any{"status": status})
	if err != nil || !c.scanner.ready() {
		return
	}
	if c.scanner.leaks(reading) {
		_, _ = fmt.Fprintf(os.Stderr, "e2e S3 sources: the %s reading is withheld: it matched a protected credential\n", name)
		return
	}
	_, _ = fmt.Fprintf(os.Stderr, "e2e S3 sources: the %s reading\n%s\n", name, reading)
}

// finish suspends the resources, so no read of theirs lands inside a later
// phase, and prints the requests MinIO traced: what every row read.
func (c *s3Run) finish() {
	c.t.Helper()
	for _, object := range []client.Object{
		&ptahv1alpha1.PtahSchema{ObjectMeta: c.meta(s3Schema)},
		&ptahv1alpha1.PtahSchema{ObjectMeta: c.meta(s3ZipSchema)},
		&ptahv1alpha1.PtahSchema{ObjectMeta: c.meta(s3LargestSchema)},
		&ptahv1alpha1.PtahMigration{ObjectMeta: c.meta(s3Migration)},
	} {
		patch := client.RawPatch(types.MergePatchType, []byte(`{"spec":{"suspend":true}}`))
		c.check(c.cluster.Client.Patch(c.ctx, object, patch, client.FieldOwner(harness.FieldOwner)), "suspend %s", object.GetName())
	}
	requests := c.requests()
	for _, request := range requests {
		if request.Host == c.host {
			c.logf("served %s %s version=%q signed=%v %d", request.API, request.Path, request.VersionID, request.Signed, request.Status)
		}
	}
	c.printReading("MinIO trace", requests)
}

// cleanup closes the trace and the port forward, and prints what the
// resources decided and what the database server logged about the phase's
// databases when the phase failed. The statuses carry no SQL and no
// credential by contract; MinIO's log is printed only once the scanner finds
// neither secret key in it, and the database server's log is projected and
// scanned (postgresServerLog).
func (c *s3Run) cleanup() {
	if c.trace != nil {
		c.trace.Close()
	}
	if c.stopForward != nil {
		c.stopForward()
	}
	if c.cluster == nil || !c.parent.Failed() {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	for _, name := range s3Schemas {
		schema := &ptahv1alpha1.PtahSchema{}
		if c.cluster.Client.Get(ctx, c.key(name), schema) == nil {
			_, _ = fmt.Fprintf(os.Stderr, "e2e S3 sources: %s status %s\n", name, c.scanned(fmt.Sprintf("%+v", schema.Status)))
		}
	}
	migration := &ptahv1alpha1.PtahMigration{}
	if c.cluster.Client.Get(ctx, c.key(s3Migration), migration) == nil {
		_, _ = fmt.Fprintf(os.Stderr, "e2e S3 sources: %s status %s\n", s3Migration, c.scanned(fmt.Sprintf("%+v", migration.Status)))
	}
	if logs, err := deploymentLogs(ctx, c.cluster, c.in.TestNamespace, s3Server); err == nil {
		_, _ = fmt.Fprintf(os.Stderr, "e2e S3 sources: MinIO log\n%s\n", c.scanned(logs))
	} else {
		_, _ = fmt.Fprintf(os.Stderr, "e2e S3 sources: MinIO log unreadable: %v\n", errors.Unwrap(err))
	}
	_, _ = fmt.Fprintf(os.Stderr, "e2e S3 sources: %s\n",
		databaseServerLog(ctx, c.cluster, c.in.TestNamespace, c.engine, c.scanner, s3Databases...))
}
