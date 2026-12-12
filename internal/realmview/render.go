package realmview

import (
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"text/tabwriter"

	"github.com/stokaro/ptah-operator/internal/realmcensus"
	"github.com/stokaro/ptah-operator/internal/statusview"
)

// Format is how a reader asked to see a census.
type Format string

const (
	// Text is the default: the realm, the census and its verdict, and a table
	// of every resource that names the realm.
	Text Format = "text"
	// JSON is the same view as a document, for a script.
	JSON Format = "json"
)

// Formats are the accepted values, in the order the help lists them.
var Formats = []Format{Text, JSON}

// Render writes one view in the requested format.
func Render(out io.Writer, view View, format Format) error {
	switch format {
	case Text:
		return renderText(out, view)
	case JSON:
		encoder := json.NewEncoder(out)
		encoder.SetIndent("", "  ")
		return encoder.Encode(view)
	default:
		return fmt.Errorf("unknown output format %q", format)
	}
}

// renderText says which realm this is and what its census decides, then lists
// every resource that names it, then every list that could not be read and
// what that leaves out.
func renderText(out io.Writer, view View) error {
	var text strings.Builder
	field := statusview.FieldWriter(&text, "", statusview.LabelWidth)
	switch realm, key := view.Realm, view.CoordinationKey; {
	case realm != nil && realm.Exists:
		field("Realm", "PtahRealm "+realm.Name)
		field("Engine", statusview.Clean(realm.Engine))
		field("Namespaces", strings.Join(realm.Namespaces, ", "))
		field("Sharing", sharingText(realm.Sharing))
	case realm != nil:
		field("Realm", "PtahRealm "+realm.Name+", which does not exist")
	case key != nil:
		field("Realm", "coordination key "+key.Key+" in namespace "+key.Namespace)
		field("Engine", statusview.Clean(key.Engine))
	}
	field("Claimants", claimantsText(view))
	field("Contested", contestedText(view.Census))

	text.WriteString("\n")
	if len(view.Members) == 0 {
		text.WriteString("No resource that could be read names this realm.\n")
	} else {
		writeMembers(&text, view.Members)
	}

	if len(view.Unread) > 0 {
		text.WriteString("\n")
		// One line each, as the views print a list they could not read, so
		// that each refusal reads whole with grep.
		for _, unread := range view.Unread {
			text.WriteString("Not read: " + unreadText(unread) + "\n")
		}
		text.WriteString("\n")
		statusview.WriteWrapped(&text, "", 80, missingText(view))
	}
	_, err := io.WriteString(out, text.String())
	return err
}

func sharingText(sharing string) string {
	switch sharing {
	case "Shared":
		return "Shared, by claimants that each set spec.target.sharedRealm"
	case "Exclusive":
		return "Exclusive, one claimant at a time"
	}
	return statusview.Clean(sharing) + ", which admits one claimant at a time"
}

func claimantsText(view View) string {
	census := view.Census
	if view.Realm != nil && !view.Realm.Exists {
		return "none: a PtahRealm that does not exist admits no resource"
	}
	if census.Claimants == 0 {
		if !census.Complete {
			return "none in the namespaces that could be read"
		}
		return "none"
	}
	line := fmt.Sprintf("%d (%d PtahSchema, %d PtahMigration)", census.Claimants, census.Schemas, census.Migrations)
	if census.Undeclared > 0 {
		line += fmt.Sprintf(", %d of them without spec.target.sharedRealm", census.Undeclared)
	}
	if !census.Complete {
		line += ", in the namespaces that could be read"
	}
	return line
}

// contestedText is the verdict. A census read in part says yes when the
// claimants it read contest the realm, since one it missed cannot settle a
// conflict, and unknown otherwise, never no.
func contestedText(census Census) string {
	switch {
	case census.Contested == nil:
		return "unknown: the claimants that could be read do not contest it, and one that could not " +
			"be read may"
	case !*census.Contested:
		return "no"
	case census.Exclusive:
		return "yes: the PtahRealm admits one claimant at a time, so each is refused with " +
			"RealmConflict until the others stop claiming it"
	default:
		return "yes: each claimant is refused with RealmConflict until every one sets " +
			"spec.target.sharedRealm, or the others stop claiming it"
	}
}

// writeMembers writes one row per resource. CENSUS is where the census places
// it now; BLOCKED is the reason its status reports it Blocked with, as the
// operator last wrote it.
func writeMembers(text *strings.Builder, members []Member) {
	table := tabwriter.NewWriter(text, 0, 0, 2, ' ', 0)
	fmt.Fprintln(table, "KIND\tNAMESPACE\tNAME\tPHASE\tCENSUS\tSHARED\tBLOCKED")
	for _, member := range members {
		shared := "no"
		if member.SharedRealm {
			shared = "yes"
		}
		fmt.Fprintf(table, "%s\t%s\t%s\t%s\t%s\t%s\t%s\n",
			member.Kind, member.Namespace, member.Name, orDash(statusview.Clean(member.Phase)),
			standingText(member), shared, blockedText(member.Blocked))
	}
	// A tabwriter writing into a strings.Builder cannot fail.
	_ = table.Flush()
}

func standingText(member Member) string {
	switch realmcensus.Standing(member.Standing) {
	case realmcensus.Claimant:
		if member.Counted {
			return "claimant"
		}
		return "not counted: its target names no realm"
	case realmcensus.NamespaceNotListed:
		return "refused: namespace not listed"
	case realmcensus.EngineMismatch:
		return "refused: another engine"
	case realmcensus.RealmNotFound:
		return "refused: no such PtahRealm"
	case realmcensus.Suspended:
		return "not counted: suspended"
	case realmcensus.Deleting:
		return "not counted: being deleted"
	}
	return statusview.Clean(member.Standing)
}

func blockedText(blocked *Blocked) string {
	switch {
	case blocked == nil:
		return "-"
	case blocked.Reason == "":
		return "(no reason)"
	}
	return statusview.Clean(blocked.Reason)
}

func orDash(value string) string {
	if value == "" {
		return "-"
	}
	return value
}

func unreadText(unread Unread) string {
	where := "across all namespaces"
	if unread.Namespace != "" {
		where = "in namespace " + unread.Namespace
	}
	if unread.Forbidden {
		return "listing " + unread.Resource + " " + where + " is forbidden to you (RBAC): " + statusview.Clean(unread.Message)
	}
	return "listing " + unread.Resource + " " + where + " failed: " + statusview.Clean(unread.Message)
}

// missingText says what the lists that could not be read leave out.
func missingText(view View) string {
	switch {
	case !view.Census.Complete && view.Census.Contested != nil:
		return "The census is incomplete: a claimant in a namespace that could not be read is missing " +
			"from it, so the operator may count more claimants than these. The realm is contested " +
			"whatever is missing: another claimant can only add to the conflict."
	case !view.Census.Complete:
		return "The census is incomplete: a claimant in a namespace that could not be read is missing " +
			"from it, so the operator may count more claimants than these, and may find the realm " +
			"contested."
	case view.Realm != nil && !view.Realm.Exists:
		return "The resources that name this realm were not all searched for. Any that exists is refused, " +
			"since no PtahRealm of this name exists, and counts against nothing."
	default:
		return "The census is complete: every namespace the realm lists was read. A resource that names " +
			"the realm from a namespace it does not list may be missing here; the realm refuses such a " +
			"resource and counts it nowhere."
	}
}
