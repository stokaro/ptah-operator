package realmcensus

import (
	operatorv1alpha1 "github.com/stokaro/ptah-operator/api/v1alpha1"
	"github.com/stokaro/ptah-operator/internal/coordination"
	"github.com/stokaro/ptah-operator/internal/fingerprint"
)

// Reading is one realm's census member by member: every resource that names
// the realm, where each one stands, and the census of the ones that count.
//
// The controller never takes one. It decides for the resource that asks, and
// reads only the namespaces the realm lists; a reading is for whoever wants
// the whole picture, the refused resources included, and decides each member
// with the same rules.
type Reading struct {
	// Exclusive is what the PtahRealm says. It is false for a coordination
	// key, and for a PtahRealm that does not exist.
	Exclusive bool
	Census    Census
	// Members are in the order they were given.
	Members []Placed
}

// Placed is one member and where it stands in the census.
type Placed struct {
	Member
	Standing Standing
	// Counted says the census counts it. Every Claimant is counted: a target
	// the API admits derives the digest of the realm it names. The field is
	// the census's answer rather than an inference from the standing, so a
	// target that derives none is shown uncounted.
	Counted bool
}

// Contested reports a census that refuses every claimant with RealmConflict.
func (r Reading) Contested() bool {
	return r.Census.Contested(r.Exclusive)
}

// Refusal is the reason the census refuses one member with, and empty when it
// refuses it nothing. A resource the realm does not admit is refused
// RealmNotAuthorized; a claimant of a contested realm, RealmConflict; a dormant
// resource is not refused, since it asks for nothing.
func (r Reading) Refusal(member Placed) operatorv1alpha1.ConditionReason {
	switch {
	case member.Standing.Refused():
		return operatorv1alpha1.ReasonRealmNotAuthorized
	case member.Counted && r.Contested():
		return operatorv1alpha1.ReasonRealmConflict
	}
	return ""
}

// OfRealm is the census of the PtahRealm called name, taken from members:
// every member that names it is placed, and every other member is left out.
// realm is nil when no PtahRealm of that name exists, which refuses every
// resource that names it.
//
// A dormant member is placed as dormant whether or not the realm admits it.
// The controller decides suspension and deletion before it takes a census, so
// a suspended resource in a namespace the realm does not list reports
// Suspended, not RealmNotAuthorized, and it is refused once it resumes.
func OfRealm(name string, realm *operatorv1alpha1.PtahRealm, members []Member) Reading {
	var reading Reading
	var digest string
	if realm != nil {
		reading.Exclusive = Exclusive(realm)
		// A realm whose own engine is unsupported admits nothing, so no
		// member reaches Count and the digest is not needed.
		digest, _ = fingerprint.DatabaseRealmDigest(string(realm.Spec.Engine), name)
	}
	for _, member := range members {
		if coordination.RealmName(member.Target) != name {
			continue
		}
		placed := Placed{Member: member, Standing: dormancy(member)}
		if placed.Standing == "" {
			placed.Standing = Refusal(realm, member.Namespace, member.Target.Engine)
		}
		if placed.Standing == "" {
			placed.Standing = Claimant
			placed.Counted = reading.Census.Count(member, digest)
		}
		reading.Members = append(reading.Members, placed)
	}
	return reading
}

// OfKey is the census of the coordination key in namespace for engine, taken
// from members. A key names a realm inside its namespace and needs nobody's
// grant, so a member is either a claimant or dormant. A member with the same
// key and an engine of another family is in another realm, and is left out
// with every member that names something else.
func OfKey(namespace, key string, engine operatorv1alpha1.DatabaseEngine, members []Member) (Reading, error) {
	digest, err := fingerprint.DatabaseCoordinationDigest(string(engine), namespace, key)
	if err != nil {
		return Reading{}, err
	}
	var reading Reading
	for _, member := range members {
		if !Claims(false, member.Namespace, member.Target, digest) {
			continue
		}
		placed := Placed{Member: member, Standing: dormancy(member)}
		if placed.Standing == "" {
			placed.Standing = Claimant
			placed.Counted = reading.Census.Count(member, digest)
		}
		reading.Members = append(reading.Members, placed)
	}
	return reading, nil
}

// dormancy is the standing of a member that runs nothing, and empty for one
// that runs. Deletion is named first: a resource being deleted that was also
// suspended is on its way out, which is the more permanent of the two.
func dormancy(member Member) Standing {
	switch {
	case member.Deleting:
		return Deleting
	case member.Suspended:
		return Suspended
	}
	return ""
}
