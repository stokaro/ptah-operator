// Package realmview reads one database realm's census for kubectl ptah realm:
// the realm, every resource that names it, where each stands, and the verdict
// the census makes.
//
// The decisions are realmcensus's, the ones the controller takes before every
// claim. What differs is the reading: the controller reads the namespaces a
// realm lists from its cache, and this reads the API server with the caller's
// permissions, across every namespace when it may, so the resources the realm
// refuses are listed beside the ones it counts. A list the API server refuses
// is named in the view, never left out of it in silence.
package realmview

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	operatorv1alpha1 "github.com/stokaro/ptah-operator/api/v1alpha1"
	"github.com/stokaro/ptah-operator/internal/fingerprint"
	"github.com/stokaro/ptah-operator/internal/realmcensus"
)

// Target is the realm a reader asks for: a PtahRealm by name, or a
// coordination key in one namespace for one engine.
type Target struct {
	// Realm is the PtahRealm's name. When it is set, the rest is empty.
	Realm string
	// Key, Namespace and Engine name a coordination key's realm.
	Key       string
	Namespace string
	Engine    operatorv1alpha1.DatabaseEngine
}

// Validate refuses a target that names no realm, or one no resource could
// name: a key, a namespace or an engine the digest refuses.
func (t Target) Validate() error {
	switch {
	case t.Realm != "" && t.Key != "":
		return errors.New("name a PtahRealm or a coordination key, not both")
	case t.Realm != "":
		// The engine does not change which realm a name is; any supported
		// one checks the name alone.
		_, err := fingerprint.DatabaseRealmDigest(string(operatorv1alpha1.DatabaseEnginePostgreSQL), t.Realm)
		return err
	case t.Key == "":
		return errors.New("name a PtahRealm, or a coordination key with --key")
	case t.Engine == "":
		return errors.New("a coordination key is a realm for one engine: pass --engine")
	}
	_, err := fingerprint.DatabaseCoordinationDigest(string(t.Engine), t.Namespace, t.Key)
	return err
}

// View is one realm's census.
type View struct {
	// Realm is the PtahRealm, for a realm named by one.
	Realm *Realm `json:"realm,omitempty"`
	// CoordinationKey is the key, for a realm named by one.
	CoordinationKey *CoordinationKey `json:"coordinationKey,omitempty"`
	Census          Census           `json:"census"`
	// Members is every resource that names the realm and could be read,
	// counted or not, by namespace, kind and name. A list that found none is
	// an empty list, not null.
	Members []Member `json:"members"`
	// Complete says every resource that names the realm was searched for: the
	// lists across all namespaces were read, or for a key, its namespace.
	Complete bool `json:"complete"`
	// Unread are the lists that could not be read, and why.
	Unread []Unread `json:"unread,omitempty"`
}

// Realm is what a PtahRealm says.
type Realm struct {
	Name string `json:"name"`
	// Exists is false when no PtahRealm of the name exists. Every resource
	// that names it is then refused, and the rest of this is empty.
	Exists     bool     `json:"exists"`
	Engine     string   `json:"engine,omitempty"`
	Namespaces []string `json:"namespaces,omitempty"`
	Sharing    string   `json:"sharing,omitempty"`
}

// CoordinationKey is a realm a key names inside one namespace.
type CoordinationKey struct {
	Key       string `json:"key"`
	Namespace string `json:"namespace"`
	Engine    string `json:"engine"`
}

// Census is the count the operator decides by, and its verdict.
type Census struct {
	Claimants  int `json:"claimants"`
	Schemas    int `json:"schemas"`
	Migrations int `json:"migrations"`
	// Undeclared is how many claimants have not set spec.target.sharedRealm.
	Undeclared int `json:"undeclared"`
	// Exclusive says the PtahRealm admits one claimant at a time.
	Exclusive bool `json:"exclusive"`
	// Contested says the census refuses every claimant with RealmConflict.
	//
	// It is absent when the census is incomplete and the claimants it read do
	// not contest the realm. A claimant the census could not read can only
	// add to the count, so a census read in part that finds the realm
	// contested is right, and one that does not decides nothing. false is
	// written only by a complete census.
	Contested *bool `json:"contested,omitempty"`
	// Complete says every namespace whose claimants count was read, so the
	// counts and the verdict are the operator's. A census can be complete
	// while the view is not: the realm refuses a resource in a namespace it
	// does not list and counts it nowhere.
	Complete bool `json:"complete"`
}

// Member is one resource that names the realm.
type Member struct {
	Kind      string `json:"kind"`
	Namespace string `json:"namespace"`
	Name      string `json:"name"`
	// Engine is the engine its target names, as written there.
	Engine string `json:"engine"`
	// Phase is status.phase, empty before the operator first wrote it.
	Phase string `json:"phase,omitempty"`
	// Standing is where the census places it: Claimant, a refusal
	// (RealmNotFound, NamespaceNotListed, EngineMismatch), or dormant
	// (Suspended, Deleting).
	Standing string `json:"standing"`
	// Counted says the census counts it.
	Counted bool `json:"counted"`
	// SharedRealm is spec.target.sharedRealm.
	SharedRealm bool `json:"sharedRealm"`
	// Refusal is the reason the census refuses it with now, RealmConflict or
	// RealmNotAuthorized, and empty when it refuses nothing.
	//
	// It is absent for a counted claimant when census.contested is absent: a
	// claimant the census could not read may contest the realm, which would
	// refuse this one with RealmConflict. Every other member's refusal is
	// decided by the realm and the member alone, and is present.
	Refusal *string `json:"refusal,omitempty"`
	// Blocked is what its status reports it Blocked with, as the operator last
	// wrote it, whatever held it.
	Blocked *Blocked `json:"blocked,omitempty"`
}

// Blocked is the reason a status reports a resource Blocked with.
type Blocked struct {
	Reason  string `json:"reason"`
	Message string `json:"message,omitempty"`
}

// Unread is one list that could not be read.
type Unread struct {
	// Resource is the plural the list asked for.
	Resource string `json:"resource"`
	// Namespace is the namespace it asked in, and empty for the list across
	// all namespaces.
	Namespace string `json:"namespace,omitempty"`
	// Forbidden says the API server refused it for want of permission.
	Forbidden bool   `json:"forbidden"`
	Message   string `json:"message"`
}

// Absent reports a realm that is not there: no PtahRealm of the name, or a key
// that a complete search found no resource naming.
func (v View) Absent() bool {
	if v.Realm != nil {
		return !v.Realm.Exists
	}
	return v.Complete && len(v.Members) == 0
}

// kinds are the two kinds that claim realms, in the order they are read.
var kinds = []struct {
	kind     realmcensus.Kind
	resource string
	newList  func() client.ObjectList
}{
	{realmcensus.Schema, "ptahschemas", func() client.ObjectList { return &operatorv1alpha1.PtahSchemaList{} }},
	{realmcensus.Migration, "ptahmigrations", func() client.ObjectList { return &operatorv1alpha1.PtahMigrationList{} }},
}

// read is what the lists returned: each member, its status, and the lists
// that could not be read.
type read struct {
	members []realmcensus.Member
	status  map[memberKey]observed
	unread  []Unread
}

type memberKey struct {
	kind            realmcensus.Kind
	namespace, name string
}

// observed is what a member's status says.
type observed struct {
	phase   string
	blocked *Blocked
}

// Load reads the census of target with reader. It fails when the API server
// refuses the PtahRealm itself or a list fails for any reason but RBAC; a list
// RBAC refuses is recorded in the view.
func Load(ctx context.Context, reader client.Reader, target Target) (View, error) {
	if err := target.Validate(); err != nil {
		return View{}, err
	}
	if target.Realm != "" {
		return loadRealm(ctx, reader, target.Realm)
	}
	return loadKey(ctx, reader, target)
}

func loadRealm(ctx context.Context, reader client.Reader, name string) (View, error) {
	var realm *operatorv1alpha1.PtahRealm
	stored := &operatorv1alpha1.PtahRealm{}
	switch err := reader.Get(ctx, client.ObjectKey{Name: name}, stored); {
	case err == nil:
		realm = stored
	case !apierrors.IsNotFound(err):
		return View{}, fmt.Errorf("read the PtahRealm %s: %w", name, err)
	}

	found := &read{status: map[memberKey]observed{}}
	complete, censusComplete := true, true
	for _, kind := range kinds {
		allRead, err := found.list(ctx, reader, kind.kind, kind.resource, kind.newList, "")
		if err != nil {
			return View{}, err
		}
		if allRead {
			continue
		}
		complete = false
		// Without the list across all namespaces, the namespaces the realm
		// lists are still the whole census: a resource anywhere else is
		// refused and counted nowhere. A realm that does not exist lists
		// none, and counts nothing whatever is out there.
		if realm == nil {
			continue
		}
		for _, namespace := range realm.Spec.Namespaces {
			listed, err := found.list(ctx, reader, kind.kind, kind.resource, kind.newList, namespace)
			if err != nil {
				return View{}, err
			}
			censusComplete = censusComplete && listed
		}
	}

	reading := realmcensus.OfRealm(name, realm, found.members)
	view := found.view(reading, complete, censusComplete)
	view.Realm = &Realm{Name: name}
	if realm != nil {
		view.Realm.Exists = true
		view.Realm.Engine = string(realm.Spec.Engine)
		view.Realm.Namespaces = slices.Clone(realm.Spec.Namespaces)
		view.Realm.Sharing = string(realm.Spec.Sharing)
	}
	return view, nil
}

func loadKey(ctx context.Context, reader client.Reader, target Target) (View, error) {
	found := &read{status: map[memberKey]observed{}}
	complete := true
	for _, kind := range kinds {
		listed, err := found.list(ctx, reader, kind.kind, kind.resource, kind.newList, target.Namespace)
		if err != nil {
			return View{}, err
		}
		complete = complete && listed
	}
	reading, err := realmcensus.OfKey(target.Namespace, target.Key, target.Engine, found.members)
	if err != nil {
		return View{}, err
	}
	view := found.view(reading, complete, complete)
	view.CoordinationKey = &CoordinationKey{Key: target.Key, Namespace: target.Namespace, Engine: string(target.Engine)}
	return view, nil
}

// list reads one kind in namespace, or in every namespace when it is empty,
// and reports whether it could. A list RBAC refuses is recorded and is not an
// error; any other failure is.
func (r *read) list(
	ctx context.Context,
	reader client.Reader,
	kind realmcensus.Kind,
	resource string,
	newList func() client.ObjectList,
	namespace string,
) (bool, error) {
	list := newList()
	var options []client.ListOption
	if namespace != "" {
		options = append(options, client.InNamespace(namespace))
	}
	if err := reader.List(ctx, list, options...); err != nil {
		if !apierrors.IsForbidden(err) {
			where := "across all namespaces"
			if namespace != "" {
				where = "in namespace " + namespace
			}
			return false, fmt.Errorf("list %s %s: %w", resource, where, err)
		}
		r.unread = append(r.unread, Unread{Resource: resource, Namespace: namespace, Forbidden: true, Message: err.Error()})
		return false, nil
	}
	switch typed := list.(type) {
	case *operatorv1alpha1.PtahSchemaList:
		for index := range typed.Items {
			schema := &typed.Items[index]
			r.add(realmcensus.SchemaMember(schema), string(schema.Status.Phase), schema.Status.Conditions)
		}
	case *operatorv1alpha1.PtahMigrationList:
		for index := range typed.Items {
			migration := &typed.Items[index]
			r.add(realmcensus.MigrationMember(migration), string(migration.Status.Phase), migration.Status.Conditions)
		}
	default:
		return false, fmt.Errorf("list %s: unexpected list type %T for %s", resource, list, kind)
	}
	return true, nil
}

func (r *read) add(member realmcensus.Member, phase string, conditions []metav1.Condition) {
	key := memberKey{member.Kind, member.Namespace, member.Name}
	if _, seen := r.status[key]; seen {
		return
	}
	r.members = append(r.members, member)
	r.status[key] = observed{phase: phase, blocked: blockedBy(member.Kind, phase, conditions)}
}

// blockedBy is what a status reports a resource Blocked with. A migration says
// it with its Blocked condition. A schema's Blocked condition carries only the
// refusals of a plan or of its verification policy, so a schema is read by
// its Blocked phase, and its Ready condition carries the reason.
func blockedBy(kind realmcensus.Kind, phase string, conditions []metav1.Condition) *Blocked {
	if kind == realmcensus.Migration {
		if blocked := meta.FindStatusCondition(conditions, operatorv1alpha1.ConditionMigrationBlocked); blocked != nil &&
			blocked.Status == metav1.ConditionTrue {
			return &Blocked{Reason: blocked.Reason, Message: blocked.Message}
		}
		return nil
	}
	if phase != string(operatorv1alpha1.PhaseBlocked) {
		return nil
	}
	if ready := meta.FindStatusCondition(conditions, operatorv1alpha1.ConditionReady); ready != nil &&
		ready.Status == metav1.ConditionFalse {
		return &Blocked{Reason: ready.Reason, Message: ready.Message}
	}
	return &Blocked{}
}

// view turns a reading into the view, member by member.
//
// A census read in part decides less than a whole one. It can miss
// claimants and never adds one, so a realm it finds contested is contested,
// and one it does not is undecided: the verdict, and the refusal of each
// claimant it counted, are left out rather than written as a "no" the
// operator may not share.
func (r *read) view(reading realmcensus.Reading, complete, censusComplete bool) View {
	contested := reading.Contested()
	decided := censusComplete || contested
	view := View{
		Census: Census{
			Claimants:  reading.Census.Total(),
			Schemas:    reading.Census.Schemas,
			Migrations: reading.Census.Migrations,
			Undeclared: reading.Census.Undeclared,
			Exclusive:  reading.Exclusive,
			Complete:   censusComplete,
		},
		Members:  make([]Member, 0, len(reading.Members)),
		Complete: complete,
		Unread:   r.unread,
	}
	if decided {
		view.Census.Contested = &contested
	}
	for _, placed := range reading.Members {
		status := r.status[memberKey{placed.Kind, placed.Namespace, placed.Name}]
		member := Member{
			Kind:        string(placed.Kind),
			Namespace:   placed.Namespace,
			Name:        placed.Name,
			Engine:      string(placed.Target.Engine),
			Phase:       status.phase,
			Standing:    string(placed.Standing),
			Counted:     placed.Counted,
			SharedRealm: placed.Target.SharedRealm,
			Blocked:     status.blocked,
		}
		if decided || !placed.Counted {
			refusal := string(reading.Refusal(placed))
			member.Refusal = &refusal
		}
		view.Members = append(view.Members, member)
	}
	slices.SortFunc(view.Members, func(left, right Member) int {
		return cmp.Or(
			cmp.Compare(left.Namespace, right.Namespace),
			cmp.Compare(left.Kind, right.Kind),
			cmp.Compare(left.Name, right.Name),
		)
	})
	return view
}
