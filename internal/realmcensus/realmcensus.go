// Package realmcensus decides who claims one database realm: which resources
// count against it, which ones a PtahRealm refuses, and when the claimants
// contest it.
//
// It reads nothing. The controller takes a census from its cache before every
// claim, through the realm index, and kubectl ptah realm takes one from the API
// server with the caller's permissions. Both decide here, so the census an
// administrator reads is the census the operator takes, and the two cannot
// drift apart.
package realmcensus

import (
	"slices"

	operatorv1alpha1 "github.com/stokaro/ptah-operator/api/v1alpha1"
	"github.com/stokaro/ptah-operator/internal/coordination"
	"github.com/stokaro/ptah-operator/internal/fingerprint"
)

// Kind is the kind of a resource that can claim a realm.
type Kind string

const (
	Schema    Kind = "PtahSchema"
	Migration Kind = "PtahMigration"
)

// Member is one PtahSchema or PtahMigration as a census reads it: where it
// is, the target its spec names, and whether it runs anything.
//
// The target comes from the spec rather than from the status: a resource the
// controller has not reconciled yet has no status target, and a realm it will
// claim on its first pass is one the census has to see now.
type Member struct {
	Kind      Kind
	Namespace string
	Name      string
	Target    operatorv1alpha1.DatabaseTargetSpec
	// Deleting and Suspended are the two ways a resource runs nothing, and a
	// resource that runs nothing claims nothing.
	Deleting  bool
	Suspended bool
}

// SchemaMember is schema as a census reads it.
func SchemaMember(schema *operatorv1alpha1.PtahSchema) Member {
	return Member{
		Kind: Schema, Namespace: schema.Namespace, Name: schema.Name, Target: schema.Spec.Target,
		Deleting: schema.DeletionTimestamp != nil, Suspended: schema.Spec.Suspend,
	}
}

// MigrationMember is migration as a census reads it.
func MigrationMember(migration *operatorv1alpha1.PtahMigration) Member {
	return Member{
		Kind: Migration, Namespace: migration.Namespace, Name: migration.Name, Target: migration.Spec.Target,
		Deleting: migration.DeletionTimestamp != nil, Suspended: migration.Spec.Suspend,
	}
}

// Dormant reports a member that runs nothing: one being deleted, or one
// suspended. Suspension is how a resource steps aside without being deleted,
// and a resource that cannot dispatch cannot take a turn at the database.
func (m Member) Dormant() bool {
	return m.Deleting || m.Suspended
}

// Census counts the resources that claim one realm and are allowed to.
//
// It carries counts and never names, because a status written in one namespace
// should not enumerate another namespace's objects.
type Census struct {
	Schemas    int
	Migrations int
	// Undeclared is how many claimants have not set spec.target.sharedRealm.
	Undeclared int
}

// Total is how many resources claim the realm.
func (c Census) Total() int {
	return c.Schemas + c.Migrations
}

// Count adds member to the census of the realm the digest names when it claims
// that realm, and reports whether it did.
//
// Count decides membership and nothing else. Whether a PtahRealm admits the
// member is the caller's to establish first: the controller reads only the
// namespaces the realm lists, and OfRealm asks Refusal.
func (c *Census) Count(member Member, digest string) bool {
	if !Claims(member.Dormant(), member.Namespace, member.Target, digest) {
		return false
	}
	switch member.Kind {
	case Schema:
		c.Schemas++
	case Migration:
		c.Migrations++
	default:
		return false
	}
	if !member.Target.SharedRealm {
		c.Undeclared++
	}
	return true
}

// Contested reports a realm more than one resource claims while the realm or
// any claimant has not agreed to share it. exclusive is what the PtahRealm
// says, and false for a coordination key, which has no PtahRealm to say it.
//
// Serialization is not ownership: two resources that never run at the same
// time still undo each other's work by taking turns. So the second claimant is
// refused rather than queued, and sharing is a statement every claimant makes
// for itself -- and, for a PtahRealm, one the administrator makes as well.
func (c Census) Contested(exclusive bool) bool {
	return c.Total() > 1 && (exclusive || c.Undeclared > 0)
}

// Claims reports whether one resource claims the realm the digest names. A
// dormant resource -- deleting, or suspended -- claims nothing.
//
// A target whose own digest cannot be derived claims nothing: the key it holds
// is one the API validation refuses, so no admitted resource can reach the same
// database through it.
func Claims(dormant bool, namespace string, target operatorv1alpha1.DatabaseTargetSpec, digest string) bool {
	if dormant {
		return false
	}
	candidate, err := coordination.Digest(namespace, target)
	if err != nil {
		return false
	}
	return candidate == digest
}

// Exclusive reports a PtahRealm that admits one claimant at a time. Anything
// but Shared is exclusive, so a sharing value this package does not know
// shares nothing.
func Exclusive(realm *operatorv1alpha1.PtahRealm) bool {
	return realm.Spec.Sharing != operatorv1alpha1.RealmSharingShared
}

// Standing is where one resource that names a realm stands in its census.
type Standing string

const (
	// Claimant is counted: the realm admits it and it runs.
	Claimant Standing = "Claimant"
	// Deleting and Suspended are not counted and not refused: the resource
	// runs nothing, so it claims nothing.
	Deleting  Standing = "Deleting"
	Suspended Standing = "Suspended"
	// RealmNotFound, NamespaceNotListed and EngineMismatch are refusals. The
	// resource goes Blocked with reason RealmNotAuthorized, whose message reads
	// the same for all three, and it is counted nowhere.
	RealmNotFound      Standing = "RealmNotFound"
	NamespaceNotListed Standing = "NamespaceNotListed"
	EngineMismatch     Standing = "EngineMismatch"
)

// Refused reports a standing the realm refuses.
func (s Standing) Refused() bool {
	switch s {
	case RealmNotFound, NamespaceNotListed, EngineMismatch:
		return true
	}
	return false
}

// Refusal says why realm refuses a claim from namespace for engine, and is
// empty when it admits the claim. realm is nil when no PtahRealm of the name
// the claim gives exists.
//
// The engines are compared as families, the way the digest compares them, so
// "postgres" in a resource and "PostgreSQL" in the realm are one engine. An
// engine the operator does not support, the realm's own included, admits
// nothing.
func Refusal(realm *operatorv1alpha1.PtahRealm, namespace string, engine operatorv1alpha1.DatabaseEngine) Standing {
	if realm == nil {
		return RealmNotFound
	}
	if !slices.Contains(realm.Spec.Namespaces, namespace) {
		return NamespaceNotListed
	}
	granted, err := fingerprint.CanonicalDatabaseEngine(string(realm.Spec.Engine))
	if err != nil {
		return EngineMismatch
	}
	claimed, err := fingerprint.CanonicalDatabaseEngine(string(engine))
	if err != nil || claimed != granted {
		return EngineMismatch
	}
	return ""
}

// Admits reports whether realm grants a claim from namespace for engine.
func Admits(realm *operatorv1alpha1.PtahRealm, namespace string, engine operatorv1alpha1.DatabaseEngine) bool {
	return Refusal(realm, namespace, engine) == ""
}
