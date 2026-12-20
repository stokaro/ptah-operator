// Package dataplane defines the narrow machine-readable contracts consumed by
// the controller. It deliberately does not import the full Ptah module.
package dataplane

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/stokaro/ptah-operator/internal/ocireference"
)

const (
	PlanFormatVersion     = 1
	SchemaArtifactType    = "application/vnd.stokaro.ptah.schema.v1"
	MigrationArtifactType = "application/vnd.stokaro.ptah.migrations.v1"

	// DriftFindingVocabularyVersion identifies the closed category vocabulary
	// accepted from native drift reports. Extending this vocabulary is a runner
	// protocol change: an older controller must reject, rather than publish, a
	// category whose disclosure contract it does not understand.
	//
	// Nothing reads this number. The refusal it describes is delivered by the
	// vocabulary itself, at both ends: a controller decoding a report and a
	// controller parsing a result frame each ask IsKnownDriftFindingCategory,
	// and an unknown category is refused there rather than compared here.
	//
	// Version 2 is Ptah v0.14.0's: the feature categories, which may carry a
	// kind, replace the per-object categories of extensions and YDB objects.
	// Version 3 is Ptah v0.16.0's, which compares more kinds of object and
	// adds their categories: comments, grants and grant options, index
	// visibility and renames, materialized views, role memberships,
	// sequences, triggers, views and validated constraints.
	// Version 4 is Ptah v0.23.0's: a column whose type narrows and a column
	// that loses its identity get categories of their own beside
	// columns_modified. Ptah v0.33.1 adds a table whose default collation
	// changes and a column whose character set converts, on MySQL and
	// MariaDB, under the same number: a manager that predates them refuses a
	// report or a frame that carries one, which is the refusal a version
	// mismatch would give. Ptah v0.44.0 adds, under the same number, a
	// constraint the declaration disables and the server holds enabled, a SQL
	// Server DENY added or removed, and a table the selection keeps whole
	// because it holds an excluded part.
	DriftFindingVocabularyVersion = 4

	// SupportedDriftContract is the version of the document `ptah schema
	// drift --format json` prints that this operator reads, and DriftCommand
	// the command that document names. Ptah gave the report a version in
	// stokaro/ptah#5173, together with the failure document the command now
	// prints in its place. A report without one comes from an earlier Ptah and
	// is refused.
	SupportedDriftContract = 1
	DriftCommand           = "schema drift"

	// MaxDriftFindingKindBytes bounds the kind a qualified category carries.
	// The longest qualified category is 25 bytes before the kind, so a category
	// the vocabulary admits is at most 153 bytes.
	MaxDriftFindingKindBytes = 128
)

var (
	mediaTypePattern               = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9!#$&^_.+-]{0,126}/[A-Za-z0-9][A-Za-z0-9!#$&^_.+-]{0,126}$`)
	verificationRequirementPattern = regexp.MustCompile(`^[a-z][a-z0-9_]{0,63}$`)
	driftFindingCategories         = []string{
		"column_charsets_converted",
		"column_identities_removed",
		"column_types_narrowed",
		"columns_added",
		"columns_modified",
		"columns_removed",
		"comments_changed",
		"constraints_added",
		"constraints_disabled",
		"constraints_removed",
		"constraints_validated",
		"data_rows_deleted",
		"data_rows_inserted",
		"data_rows_updated",
		"denies_added",
		"denies_removed",
		"enum_values_added",
		"enum_values_removed",
		"enums_added",
		"enums_removed",
		"functions_added",
		"functions_modified",
		"functions_removed",
		"grant_options_added",
		"grant_options_removed",
		"grants_added",
		"grants_removed",
		"index_visibility_changed",
		"indexes_added",
		"indexes_removed",
		"indexes_renamed",
		"materialized_views_added",
		"materialized_views_modified",
		"materialized_views_removed",
		"removals_blocked",
		"rls_enabled_tables_added",
		"rls_enabled_tables_removed",
		"rls_force_added",
		"rls_force_removed",
		"rls_policies_added",
		"rls_policies_modified",
		"rls_policies_removed",
		"role_memberships_added",
		"role_memberships_modified",
		"role_memberships_removed",
		"roles_added",
		"roles_modified",
		"roles_removed",
		"schemas_added",
		"schemas_modified",
		"schemas_removed",
		"sequences_added",
		"sequences_modified",
		"sequences_removed",
		"table_collations_changed",
		"table_constraints_added",
		"table_constraints_removed",
		"tables_added",
		"tables_removed",
		"triggers_added",
		"triggers_modified",
		"triggers_removed",
		"undecided",
		"unique_protections_removed",
		"vector_dimension_changed",
		"views_added",
		"views_modified",
		"views_removed",
	}
	// driftFindingQualifiedCategories are written bare or followed by
	// ":<kind>", where the kind names the type of object a feature owner
	// planned, such as ptah.run/pgextension/extension-change. A type is not an
	// object: the kind names no table, role or row.
	driftFindingQualifiedCategories = []string{
		"feature_access_narrowed",
		"feature_access_unchanged",
		"feature_access_unknown",
		"feature_access_widened",
		"feature_changes",
	}
	// driftFindingKindPattern is the kind a qualified category may carry: a
	// lowercase dotted domain, then one or more path segments. It is narrower
	// than what Ptah accepts as a kind, which admits any character but space,
	// control and backslash; every kind Ptah's own feature owners declare fits
	// it, and a kind outside it is refused as an unknown category is.
	driftFindingKindPattern = regexp.MustCompile(`^` + DriftFindingKindPattern + `$`)
	driftFindingCategorySet = func() map[string]struct{} {
		categories := make(map[string]struct{}, len(driftFindingCategories))
		for _, category := range driftFindingCategories {
			categories[category] = struct{}{}
		}
		return categories
	}()
)

// DriftFindingKindPattern is the unanchored form of driftFindingKindPattern,
// which the PtahSchema status patterns for a finding's category and an
// inventory entry's kind repeat.
const DriftFindingKindPattern = `[a-z0-9]([a-z0-9-]*[a-z0-9])?(\.[a-z0-9]([a-z0-9-]*[a-z0-9])?)+(/[A-Za-z0-9_-][A-Za-z0-9._-]*)+`

// DriftFindingCategories returns a copy of the closed machine vocabulary's
// fixed categories.
//
// It is the list the pinned Ptah can emit. support/ptah-drift-categories.json
// records that list, and hack/ptahdriftcategories holds the record to the
// pinned source and this list to the record.
// An unknown category is refused rather than published or dropped. The status pattern could not store it, and leaving it out would
// understate the report's count and its highest severity.
//
// Changing the list moves the PtahSchema status pattern and the CRD schema
// version together. DriftFindingVocabularyVersion and the frame version stay
// for a category added: a controller that predates it refuses a frame
// carrying it, which is the refusal a version mismatch would give.
func DriftFindingCategories() []string {
	return append([]string(nil), driftFindingCategories...)
}

// DriftFindingQualifiedCategories returns a copy of the categories a report
// writes either bare or followed by ":<kind>".
func DriftFindingQualifiedCategories() []string {
	return append([]string(nil), driftFindingQualifiedCategories...)
}

// IsKnownDriftFindingCategory reports whether category belongs to the closed
// machine vocabulary: a fixed category, or a qualified one, bare or with a
// kind of the expected form and length.
func IsKnownDriftFindingCategory(category string) bool {
	if _, known := driftFindingCategorySet[category]; known {
		return true
	}
	base, kind, qualified := strings.Cut(category, ":")
	if !slices.Contains(driftFindingQualifiedCategories, base) {
		return false
	}
	return !qualified || (len(kind) <= MaxDriftFindingKindBytes && driftFindingKindPattern.MatchString(kind))
}

// DriftFindingUndecided is the category a drift report counts the declared
// objects under whose existence the comparison did not establish: the read of
// the database did not describe their kind, so nothing checked them. It is no
// difference. Ptah rates it a warning, and its drift stays false when it is
// the only finding.
const DriftFindingUndecided = "undecided"

// UndecidedOnly reports whether findings holds at least one finding and every
// one of them is DriftFindingUndecided: a report that found no difference and
// could not decide some declared objects.
func UndecidedOnly(findings []DriftFinding) bool {
	if len(findings) == 0 {
		return false
	}
	for _, finding := range findings {
		if finding.Category != DriftFindingUndecided {
			return false
		}
	}
	return true
}

type ResolveReport struct {
	Reference       string `json:"reference"`
	PinnedReference string `json:"pinned_reference"`
	Digest          string `json:"digest"`
	MediaType       string `json:"media_type"`
	Size            int64  `json:"size"`
}

type VerificationFinding struct {
	Requirement string `json:"requirement"`
	Detail      string `json:"detail"`
}

type VerifyReport struct {
	Reference string                `json:"reference"`
	Digest    string                `json:"digest"`
	Satisfied []string              `json:"satisfied"`
	Findings  []VerificationFinding `json:"findings"`
}

type InspectReport struct {
	Reference       string `json:"reference"`
	PinnedReference string `json:"pinned_reference"`
	Digest          string `json:"digest"`
	MediaType       string `json:"media_type"`
	Size            int64  `json:"size"`
	ArtifactType    string `json:"artifact_type"`
}

type DriftFinding struct {
	Category string `json:"category"`
	Count    int32  `json:"count"`
	Severity string `json:"severity"`
}

// DriftInventoryEntry counts one kind of object on both sides of the
// comparison the drift report made: how many the desired schema declares and
// how many the database holds, within the compared scope. Kind joins the
// inventory to the findings: "tables" is the stem of tables_added and
// tables_removed, and "ptah.run/pgextension/extension-change" is the kind
// feature_changes:ptah.run/pgextension/extension-change carries. It names no
// object.
//
// The counts are int32, as status stores them: a count past that fails to
// decode, and the report with it.
type DriftInventoryEntry struct {
	Kind     string `json:"kind"`
	Desired  int32  `json:"desired"`
	Observed int32  `json:"observed"`
}

type DriftReport struct {
	ContractVersion  int             `json:"contract_version"`
	Command          string          `json:"command"`
	Drift            bool            `json:"drift"`
	Failed           bool            `json:"failed"`
	FailureThreshold string          `json:"failure_threshold"`
	HighestSeverity  string          `json:"highest_severity"`
	Dialect          string          `json:"dialect,omitempty"`
	Sources          string          `json:"sources,omitempty"`
	DatabaseURL      string          `json:"database_url,omitempty"`
	IgnoredTables    []string        `json:"ignored_tables,omitempty"`
	Findings         []DriftFinding  `json:"findings,omitempty"`
	Diff             json.RawMessage `json:"diff,omitempty"`
	// Inventory is absent from a Ptah that does not count, which the
	// operator reads as a report with no inventory rather than an empty one.
	Inventory []DriftInventoryEntry `json:"inventory,omitempty"`
	// UnmatchedExclude names the --exclude selectors that matched no object,
	// in Ptah's order: each a comma-separated part of a value passed, as often
	// as the values name it. Ptah v0.44.0 writes it; the runner holds it with
	// HoldUnmatchedExclude.
	UnmatchedExclude []string `json:"unmatched_exclude,omitempty"`
	// Error is present only on the failure document the command prints in
	// place of a report, which DecodeDrift refuses and DecodeDriftFailure
	// reads.
	Error *CommandError `json:"error,omitempty"`
}

// MaxDriftInventoryEntries bounds a report's inventory, as
// status.target.inventory bounds it: each kind once, stem or feature kind, and
// every kind the vocabulary pairs fits under it.
const MaxDriftInventoryEntries = 128

// IsKnownDriftInventoryKind reports whether kind is one an inventory counts:
// the stem of a pair of fixed finding categories, an addition and a removal,
// or the kind a feature owner's qualified categories carry, such as
// ptah.run/pgextension/extension-change (stokaro/ptah#5149).
func IsKnownDriftInventoryKind(kind string) bool {
	_, added := driftFindingCategorySet[kind+"_added"]
	_, removed := driftFindingCategorySet[kind+"_removed"]
	if kind != "" && added && removed {
		return true
	}
	return len(kind) <= MaxDriftFindingKindBytes && driftFindingKindPattern.MatchString(kind)
}

type PlanStatement struct {
	SQL      string `json:"sql"`
	Severity string `json:"severity"`
	Reason   string `json:"reason"`
	// Transactions, Owned, Access and AccessReason are what Ptah v0.14.0
	// records on a statement a feature owner rendered: CREATE EXTENSION, or a
	// row-security policy. The strict decoder refused every such plan until
	// they were declared. The operator reads none of them and carries the plan
	// bytes as they are. Ptah folds the access assessment into Severity, and
	// refuses a plan whose severity is lower than its assessment requires each
	// time it reads one, so the plan Job's dry run checks the plan before the
	// operator publishes it. The privilege kinds are still read from the SQL.
	Transactions []string `json:"transactions,omitempty"`
	Owned        bool     `json:"owned,omitempty"`
	Access       string   `json:"access,omitempty"`
	AccessReason string   `json:"access_reason,omitempty"`
	// Effects is what Ptah v0.26.0 records the statement does to the objects
	// it changes, computed from the database the plan read
	// (stokaro/ptah#5954): for a PostgreSQL view, its security options before
	// the statement runs and after, and from Ptah v0.29.3 on, a MySQL or
	// MariaDB view's sql_security (stokaro/ptah#6098). A statement Ptah does
	// not describe carries none, and neither does any statement of a plan from
	// an earlier Ptah. The privilege reading takes from it a PostgreSQL view's
	// security_invoker and whether a MySQL or MariaDB view read with its
	// readers' rights before and after, and everything else from the SQL.
	Effects []PlanEffect `json:"effects,omitempty"`
}

// PlanFile is the plan document `schema plan --output` saves. It is decoded
// strictly: a field it does not declare refuses the plan.
//
// A statement's inputs, which Ptah v0.17.0 writes only for an engine an
// executable provider serves, stay undeclared on purpose. An input names an
// environment variable that Ptah reads with os.LookupEnv in its own process at
// Apply and hands to the provider, and in an Apply Pod that environment holds
// the database credential, so an approved plan could name it. The operator
// runs PostgreSQL and MySQL, which Ptah plans without a provider, and refuses
// a plan that carries the field.
type PlanFile struct {
	FormatVersion   int      `json:"format_version"`
	Name            string   `json:"name"`
	Dialect         string   `json:"dialect"`
	FromFingerprint string   `json:"from_fingerprint"`
	ToFingerprint   string   `json:"to_fingerprint"`
	Exclude         []string `json:"exclude,omitempty"`
	// SchemasBeyondURL names the schemas the source fingerprint covers that the
	// connection URL's own scope does not: a desired state that names a schema
	// other than the one a schema-scoped URL connects to. Ptah reads the same
	// set again when it verifies the plan before applying it. The operator
	// carries the plan bytes as they are and reads nothing from this field; it
	// is declared so the strict decoder accepts a plan that has it.
	SchemasBeyondURL []string `json:"schemas_beyond_url,omitempty"`
	// Scope is what the connection URL covered when Ptah computed the plan. Ptah
	// v0.19.0 records it so that a stale plan's refusal can name both scopes
	// (stokaro/ptah#5239), and it decides nothing else. The operator reads
	// nothing from it either; it is declared so the strict decoder accepts every
	// plan Ptah saves since then.
	Scope *PlanScope `json:"scope,omitempty"`
	// PlacedSchema is the schema Ptah v0.30.0 placed every name the desired
	// state writes without a schema in, on a PostgreSQL URL that pins no
	// search_path (stokaro/ptah#6132). Every statement then names that
	// schema, and the Apply's rehearsal and its check after the statements
	// place the names there again, whatever dev database the Apply has, which
	// is none. The operator reads nothing from it and carries the plan bytes
	// as they are; it is declared so the strict decoder accepts every such
	// plan.
	PlacedSchema string `json:"placed_schema,omitempty"`
	// ManagedRows and RowsFingerprint describe the declared row sets this plan
	// read, and the state it read them in. A plan that changes declared rows
	// carries both, and a plan that changes only structure carries neither.
	//
	// They are names and a digest: a table, its key columns and the columns the
	// declaration owns, plus one fingerprint over the rows as they were. No row
	// value appears here, which is what lets the operator read them, publish
	// them and report on them while no declared value reaches status, an Event
	// or an ordinary log.
	ManagedRows     []PlanRowSet `json:"managed_rows,omitempty"`
	RowsFingerprint string       `json:"rows_fingerprint,omitempty"`
	// Roundings are the column type changes of the plan that can lose
	// fractional digits or a time zone, or that convert values Ptah cannot
	// read, whose rows Ptah v0.37.0 and later read when it computed the plan
	// and found no value the change would alter. `schema apply --plan` reads
	// them again and refuses the plan with rounded-values while a row has come
	// to hold such a value, so a row written between the plan and the Apply is
	// not rounded unapproved. The operator carries the plan bytes as they are
	// and decides nothing from them; they are declared so the strict decoder
	// accepts every such plan.
	Roundings []PlanRounding `json:"roundings,omitempty"`
	// ValueRoundingAllowed records that Ptah computed the plan with
	// --allow-value-rounding, so its Apply reads no row before a column type
	// change and rounds what the rows hold. The runner never passes the flag,
	// so a plan that records it is not one the operator asked for and is
	// refused; it is declared so the refusal names it rather than the decoder.
	ValueRoundingAllowed bool            `json:"value_rounding_allowed,omitempty"`
	Destructive          bool            `json:"destructive"`
	Statements           []PlanStatement `json:"statements"`
	// Annotations are the notes Ptah writes beside the statements, each before
	// the statement its position names, or after the last at the count of
	// them. Since Ptah v0.30.0 a built-in engine's plan carries them too: a
	// change Ptah cannot plan, such as a generated column's new expression on
	// a PostgreSQL before 17, is a note and no statement (stokaro/ptah#6165).
	// A note runs nothing, and the plan's digest covers it as it covers the
	// statements. The operator shows a note and executes nothing from it.
	Annotations []PlanAnnotation `json:"annotations,omitempty"`
	// Omissions are the declarations of the desired state that the statements
	// leave out, because the target cannot carry them, such as a MySQL table
	// option in a schema planned for PostgreSQL. Ptah v0.34.0 records them in
	// the plan (stokaro/ptah#6395), where the plan's digest covers them, and
	// `schema apply --plan` warns about each again on its standard error. The
	// operator carries the plan bytes as they are and decides nothing from
	// them; they are declared so the strict decoder accepts every such plan.
	Omissions []PlanOmission `json:"omissions,omitempty"`

	// PrivilegeChanges are the kinds of authority the statements change, read
	// by the operator from the SQL: grants, role membership, ownership,
	// row-security policies and definer rights. A view's security_invoker is
	// read from the statement's effects where Ptah recorded them. Ptah's
	// document has no such field and cannot supply one, since a plan is
	// decoded strictly; the list is the operator's own, in the order
	// PrivilegeChangeKinds gives.
	PrivilegeChanges []string `json:"-"`
}

// PlanAnnotation is one note of a plan: Text, written before the statement at
// index Before, or after the last statement where Before is their count.
type PlanAnnotation struct {
	Before int    `json:"before"`
	Text   string `json:"text"`
}

// PlanOmission is one declaration a plan's statements leave out, as Ptah
// v0.34.0 records it: the target, a stable reason, the kind and name of the
// object that owns the declaration, and the property it lost, empty when the
// whole object was lost. Detail is the declared value, Remedy how to keep the
// declaration on this target where one exists, and Commented says the
// statements already carry a comment that says the same.
type PlanOmission struct {
	Dialect   string `json:"dialect"`
	Reason    string `json:"reason"`
	Kind      string `json:"kind"`
	Name      string `json:"name"`
	Property  string `json:"property,omitempty"`
	Detail    string `json:"detail,omitempty"`
	Remedy    string `json:"remedy,omitempty"`
	Commented bool   `json:"commented,omitempty"`
}

// PlanRounding is one column type change a plan records under roundings: the
// column, the type the database held and the type the plan converts it to, as
// Ptah v0.44.0 writes them. Collation and CodePageConversion describe a SQL
// Server conversion, Temporal a time rather than a number, and Unread a
// conversion whose values Ptah cannot read and checks for NULL only.
type PlanRounding struct {
	Table              string `json:"table"`
	Column             string `json:"column"`
	HeldType           string `json:"held_type"`
	DeclaredType       string `json:"declared_type"`
	Collation          string `json:"collation,omitempty"`
	CodePageConversion bool   `json:"code_page_conversion,omitempty"`
	Temporal           bool   `json:"temporal,omitempty"`
	Unread             bool   `json:"unread,omitempty"`
}

// PlanScope is what the URL of a saved plan covered: "realm" for every schema of
// a PostgreSQL database, or "schema" with the name of the one schema or MySQL
// database it pins.
type PlanScope struct {
	Kind string `json:"kind"`
	Name string `json:"name,omitempty"`
}

// PlanRowSet is one declared row set a plan read: the table it owns, the
// columns that identify a row in it, and the columns the declaration writes.
type PlanRowSet struct {
	Schema  string   `json:"schema,omitempty"`
	Table   string   `json:"table"`
	Keys    []string `json:"keys"`
	Columns []string `json:"columns"`
}

// VerifyRefusalDiagnostics is what `ptah oci verify` writes to standard error
// when the policy refuses an artifact: the report's own findings, as one
// sentence and a line for each, after the report on standard output and before
// exit status 2. The harness row schema-verify-refused/verify-other-type holds
// this text to the pinned image.
//
// The runner compares a verification's standard error with this and nothing
// looser, so a line the report does not hold is not read as a refusal.
func VerifyRefusalDiagnostics(report VerifyReport) string {
	var text strings.Builder
	fmt.Fprintf(&text, "error: the artifact does not satisfy the verification policy (%s)", report.Reference)
	for _, finding := range report.Findings {
		fmt.Fprintf(&text, "\n  %s: %s", finding.Requirement, finding.Detail)
	}
	text.WriteByte('\n')
	return text.String()
}

func DecodeResolve(data []byte) (ResolveReport, error) {
	var report ResolveReport
	if err := decodeJSON(data, &report, false); err != nil {
		return ResolveReport{}, fmt.Errorf("decode resolve report: %w", err)
	}
	if !validDigest(report.Digest) {
		return ResolveReport{}, fmt.Errorf("resolve report does not contain a matching immutable SHA-256 reference")
	}
	if _, err := ocireference.Parse(report.Reference); err != nil {
		return ResolveReport{}, fmt.Errorf("resolve report contains an invalid requested reference: %w", err)
	}
	if err := ocireference.ValidateResolution(report.Reference, report.PinnedReference, report.Digest); err != nil {
		return ResolveReport{}, fmt.Errorf("resolve report does not bind immutable content: %w", err)
	}
	if report.Size < 0 || !mediaTypePattern.MatchString(report.MediaType) {
		return ResolveReport{}, fmt.Errorf("resolve report contains invalid descriptor metadata")
	}
	return report, nil
}

func DecodeVerify(data []byte) (VerifyReport, error) {
	var report VerifyReport
	if err := decodeJSON(data, &report, false); err != nil {
		return VerifyReport{}, fmt.Errorf("decode verification report: %w", err)
	}
	if !validDigest(report.Digest) || ocireference.ValidatePinned(report.Reference, report.Digest) != nil {
		return VerifyReport{}, fmt.Errorf("verification report is missing reference or digest")
	}
	if report.Satisfied == nil || report.Findings == nil {
		return VerifyReport{}, fmt.Errorf("verification report lists must be arrays")
	}
	if len(report.Satisfied) > 64 || len(report.Findings) > 64 {
		return VerifyReport{}, fmt.Errorf("verification report exceeds the supported requirement count")
	}
	seen := make(map[string]struct{}, len(report.Satisfied)+len(report.Findings))
	for _, requirement := range report.Satisfied {
		if !verificationRequirementPattern.MatchString(requirement) {
			return VerifyReport{}, fmt.Errorf("verification report contains an invalid satisfied requirement")
		}
		if _, duplicate := seen[requirement]; duplicate {
			return VerifyReport{}, fmt.Errorf("verification report contains a duplicate requirement")
		}
		seen[requirement] = struct{}{}
	}
	for _, finding := range report.Findings {
		if !verificationRequirementPattern.MatchString(finding.Requirement) ||
			strings.TrimSpace(finding.Detail) == "" || len(finding.Detail) > 4096 {
			return VerifyReport{}, fmt.Errorf("verification report contains an incomplete finding")
		}
		if _, duplicate := seen[finding.Requirement]; duplicate {
			return VerifyReport{}, fmt.Errorf("verification report contains a duplicate requirement")
		}
		seen[finding.Requirement] = struct{}{}
	}
	return report, nil
}

func DecodeInspect(data []byte) (InspectReport, error) {
	var report InspectReport
	// The native inspection report also carries annotations, layers, and
	// subjects. They are intentionally discarded at this boundary; only the
	// immutable descriptor and artifact type are allowed into the runner frame.
	if err := decodeJSON(data, &report, false); err != nil {
		return InspectReport{}, fmt.Errorf("decode inspect report: %w", err)
	}
	if !validDigest(report.Digest) {
		return InspectReport{}, fmt.Errorf("inspect report does not identify immutable content")
	}
	if err := ocireference.ValidateResolution(report.Reference, report.PinnedReference, report.Digest); err != nil {
		return InspectReport{}, fmt.Errorf("inspect report does not bind immutable content: %w", err)
	}
	if strings.TrimSpace(report.ArtifactType) == "" {
		return InspectReport{}, fmt.Errorf("inspect report is missing artifact_type")
	}
	if report.Size < 0 || !mediaTypePattern.MatchString(report.MediaType) {
		return InspectReport{}, fmt.Errorf("inspect report contains invalid descriptor metadata")
	}
	return report, nil
}

// DecodeDrift maps the CLI's configured failure threshold into a domain
// result. Drift may be reported without failing the command.
func DecodeDrift(data []byte, exitCode int) (DriftReport, error) {
	var report DriftReport
	if err := decodeJSON(data, &report, false); err != nil {
		return DriftReport{}, fmt.Errorf("decode drift report: %w", err)
	}
	if report.ContractVersion != SupportedDriftContract {
		return DriftReport{}, fmt.Errorf("drift report contract version %d is not the %d this operator reads",
			report.ContractVersion, SupportedDriftContract)
	}
	if report.Command != DriftCommand {
		return DriftReport{}, fmt.Errorf("drift report names another command than %s", DriftCommand)
	}
	// A failure document is not a report. Its message is not repeated: it is
	// what Ptah or the database wrote, and DecodeDriftFailure reads its kind.
	if report.Error != nil {
		return DriftReport{}, fmt.Errorf("drift observation failed")
	}
	// Ptah fails a check it could not complete. Where the only findings are
	// declared objects it could not decide, the report says failed with no
	// drift found (stokaro/ptah#3850), and nothing else may.
	if report.Failed && !report.Drift && !UndecidedOnly(report.Findings) {
		return DriftReport{}, fmt.Errorf("drift report says failed=true without drift or undecided objects alone")
	}
	if report.Failed && exitCode != 1 {
		return DriftReport{}, fmt.Errorf("drift report says failed=true but process exited %d instead of 1", exitCode)
	}
	if !report.Failed && exitCode != 0 {
		return DriftReport{}, fmt.Errorf("drift report says failed=false but process exited %d instead of 0", exitCode)
	}
	if report.Drift && strings.TrimSpace(report.HighestSeverity) == "" {
		return DriftReport{}, fmt.Errorf("drift report is missing highest_severity")
	}
	seenFindings := make(map[string]struct{}, len(report.Findings))
	for _, finding := range report.Findings {
		if finding.Count <= 0 || !IsKnownDriftFindingCategory(finding.Category) || !knownSeverity(finding.Severity) {
			return DriftReport{}, fmt.Errorf("drift report contains an invalid finding")
		}
		if _, duplicate := seenFindings[finding.Category]; duplicate {
			return DriftReport{}, fmt.Errorf("drift report contains a duplicate finding category")
		}
		seenFindings[finding.Category] = struct{}{}
	}
	if err := validateDriftInventory(report.Inventory); err != nil {
		return DriftReport{}, err
	}
	return report, nil
}

// validateDriftInventory holds an inventory to the vocabulary: each kind
// once, a kind the findings could name, and no negative count.
func validateDriftInventory(inventory []DriftInventoryEntry) error {
	if len(inventory) > MaxDriftInventoryEntries {
		return fmt.Errorf("drift report counts %d kinds, more than the %d any vocabulary pairs",
			len(inventory), MaxDriftInventoryEntries)
	}
	seen := make(map[string]struct{}, len(inventory))
	for _, entry := range inventory {
		if !IsKnownDriftInventoryKind(entry.Kind) {
			return fmt.Errorf("drift report counts a kind no finding category names")
		}
		if _, repeated := seen[entry.Kind]; repeated {
			return fmt.Errorf("drift report counts kind %s twice", entry.Kind)
		}
		seen[entry.Kind] = struct{}{}
		if entry.Desired < 0 || entry.Observed < 0 {
			return fmt.Errorf("drift report counts kind %s below zero", entry.Kind)
		}
	}
	return nil
}

// DriftReportDigest identifies the exact comparison result emitted by one
// drift read. It is deliberately not a database-schema fingerprint: only a
// native plan's from_fingerprint may authorize an Apply. The digest is useful
// for audit and change detection without inventing a second schema identity.
func DriftReportDigest(report DriftReport) (string, error) {
	if len(report.Diff) == 0 || bytes.Equal(bytes.TrimSpace(report.Diff), []byte("null")) {
		return "", fmt.Errorf("drift report is missing its comparison diff")
	}
	var diff any
	if err := decodeJSON(report.Diff, &diff, false); err != nil {
		return "", fmt.Errorf("decode drift comparison diff: %w", err)
	}
	if _, ok := diff.(map[string]any); !ok {
		return "", fmt.Errorf("drift comparison diff must be a JSON object")
	}
	canonical, err := json.Marshal(struct {
		Dialect       string   `json:"dialect"`
		IgnoredTables []string `json:"ignored_tables"`
		Diff          any      `json:"diff"`
	}{
		Dialect:       strings.ToLower(strings.TrimSpace(report.Dialect)),
		IgnoredTables: append([]string(nil), report.IgnoredTables...),
		Diff:          diff,
	})
	if err != nil {
		return "", fmt.Errorf("encode drift report identity: %w", err)
	}
	digest := sha256.Sum256(canonical)
	return "sha256:" + hex.EncodeToString(digest[:]), nil
}

// DialectMatches reports whether a Ptah report dialect belongs to the
// explicitly configured database engine.
func DialectMatches(engine, dialect string) bool { return dialectMatches(engine, dialect) }

// StatementsSQL renders a plan's statements as they were stored.
//
// One statement per entry, in the order the plan holds them, each terminated
// once. Nothing is re-split on a semicolon: a statement may carry one inside a
// string, a comment or a function body, and splitting there would hand a reader
// SQL the plan never held.
func StatementsSQL(plan PlanFile) string {
	var sql strings.Builder
	for _, statement := range plan.Statements {
		text := strings.TrimSpace(statement.SQL)
		if text == "" {
			continue
		}
		sql.WriteString(strings.TrimSuffix(text, ";"))
		sql.WriteString(";\n")
	}
	return sql.String()
}

func DecodePlan(data []byte, expectedDialect string) (PlanFile, error) {
	plan, err := decodePlanDocument(data, expectedDialect)
	if err != nil {
		return PlanFile{}, err
	}
	if len(plan.Statements) == 0 {
		return PlanFile{}, fmt.Errorf("plan contains no statements")
	}
	if err := validateManagedRows(plan); err != nil {
		return PlanFile{}, err
	}
	hasDestructive := false
	privileges := make(map[string]bool)
	leavesParent := partitionDetachmentsLeavingParent(plan.Statements, plan.Dialect)
	drops := newViewDrops()
	for i, statement := range plan.Statements {
		if strings.TrimSpace(statement.SQL) == "" || !knownSeverity(statement.Severity) {
			return PlanFile{}, fmt.Errorf("plan statement %d is empty or has unknown severity %q", i, statement.Severity)
		}
		if credentialBearingPrincipalDDL(statement.SQL, plan.Dialect) {
			return PlanFile{}, fmt.Errorf("plan statement %d contains credential-bearing principal DDL", i)
		}
		if conservativelyDestructiveDDL(statement.SQL, plan.Dialect) || leavesParent[i] {
			plan.Statements[i].Severity = "destructive"
		}
		hasDestructive = hasDestructive || strings.EqualFold(plan.Statements[i].Severity, "destructive")
		for _, kind := range privilegeChanges(statement, plan.Dialect, drops) {
			privileges[kind] = true
		}
	}
	if hasDestructive {
		// Safety metadata emitted by an executor may under-classify rendered SQL.
		// The operator may only raise the classification; it never lowers an
		// executor's destructive marker.
		plan.Destructive = true
	}
	// "Destructive" means data can be lost, and a plan that grants, delegates
	// or rebinds authority loses nothing. The privilege class is read
	// separately and is independent of the severity Ptah gave each statement,
	// so a statement Ptah called safe is still raised. The one thing Ptah's
	// document decides in it is whether a view's security_invoker changes,
	// from the values before and after that Ptah read from the database, and
	// the plan's source fingerprint covers those values.
	plan.PrivilegeChanges = nil
	for _, kind := range privilegeChangeKinds {
		if privileges[kind] {
			plan.PrivilegeChanges = append(plan.PrivilegeChanges, kind)
		}
	}
	return plan, nil
}

// DecodeNotePlan reads the plan Ptah saves since v0.30.0 when the only
// difference it found is one it cannot plan: no statement, and the notes that
// say what differs and why it was not planned (stokaro/ptah#6165). The plan
// runs nothing, so it is not one to publish, approve or apply, and the notes
// are what a reader needs. It is decoded as strictly as an executable plan,
// and a plan with any statement, or with no note, is not one.
func DecodeNotePlan(data []byte, expectedDialect string) (PlanFile, error) {
	plan, err := decodePlanDocument(data, expectedDialect)
	if err != nil {
		return PlanFile{}, err
	}
	if len(plan.Statements) != 0 {
		return PlanFile{}, fmt.Errorf("a plan of notes holds %d statements", len(plan.Statements))
	}
	if len(plan.Annotations) == 0 {
		return PlanFile{}, fmt.Errorf("plan contains no statements and no notes")
	}
	if len(plan.ManagedRows) != 0 || plan.RowsFingerprint != "" || plan.Destructive || len(plan.Roundings) != 0 {
		return PlanFile{}, fmt.Errorf("a plan of notes describes a change")
	}
	return plan, nil
}

// decodePlanDocument decodes a saved plan strictly and checks what every plan
// holds, whether it has statements or only notes.
func decodePlanDocument(data []byte, expectedDialect string) (PlanFile, error) {
	var plan PlanFile
	if err := decodeJSON(data, &plan, true); err != nil {
		return PlanFile{}, fmt.Errorf("decode plan document: %w", err)
	}
	if plan.FormatVersion != PlanFormatVersion {
		return PlanFile{}, fmt.Errorf("unsupported plan format_version %d", plan.FormatVersion)
	}
	if strings.TrimSpace(plan.Name) == "" || strings.TrimSpace(plan.FromFingerprint) == "" ||
		strings.TrimSpace(plan.ToFingerprint) == "" {
		return PlanFile{}, fmt.Errorf("plan is missing its name or state fingerprints")
	}
	if !dialectMatches(expectedDialect, plan.Dialect) {
		return PlanFile{}, fmt.Errorf("plan dialect %q does not match target engine %q", plan.Dialect, expectedDialect)
	}
	if plan.ValueRoundingAllowed {
		return PlanFile{}, fmt.Errorf("plan was computed with --allow-value-rounding, which the runner does not pass")
	}
	if err := validateRoundings(plan); err != nil {
		return PlanFile{}, err
	}
	// Ptah writes the notes in order, each at a statement or after the last,
	// and each says something.
	previous := 0
	for i, note := range plan.Annotations {
		if note.Before < previous || note.Before > len(plan.Statements) || strings.TrimSpace(note.Text) == "" {
			return PlanFile{}, fmt.Errorf("plan note %d is empty or out of place", i)
		}
		previous = note.Before
	}
	return plan, nil
}

// validateManagedRows refuses a declared-row description the operator cannot
// carry: a fingerprint that is not one, a row set that names no table, and a
// row set that names no key or no column, which could not describe a row.
//
// The two fields arrive together or not at all. A plan that read declared rows
// records what it read them as, and a fingerprint without the row sets it was
// computed over is a staleness check nothing can reproduce.
func validateManagedRows(plan PlanFile) error {
	if plan.RowsFingerprint != "" && !validDigest(plan.RowsFingerprint) {
		return fmt.Errorf("plan rows_fingerprint is not an exact SHA-256 digest")
	}
	if len(plan.ManagedRows) == 0 {
		if plan.RowsFingerprint != "" {
			return fmt.Errorf("plan carries a rows fingerprint and no declared row set")
		}
		return nil
	}
	if plan.RowsFingerprint == "" {
		return fmt.Errorf("plan carries declared row sets and no rows fingerprint")
	}
	seen := make(map[string]bool, len(plan.ManagedRows))
	for index, rowSet := range plan.ManagedRows {
		if !planIdentifier(rowSet.Table) {
			return fmt.Errorf("plan declared row set %d names no table", index)
		}
		if rowSet.Schema != "" && !planIdentifier(rowSet.Schema) {
			return fmt.Errorf("plan declared row set %d names an invalid schema", index)
		}
		if len(rowSet.Keys) == 0 || len(rowSet.Columns) == 0 {
			return fmt.Errorf("plan declared row set %d names no key or no column", index)
		}
		for _, name := range append(append([]string(nil), rowSet.Keys...), rowSet.Columns...) {
			if !planIdentifier(name) {
				return fmt.Errorf("plan declared row set %d names an invalid column", index)
			}
		}
		qualified := rowSet.Schema + "." + rowSet.Table
		if seen[qualified] {
			return fmt.Errorf("plan describes the declared rows of %s twice", qualified)
		}
		seen[qualified] = true
	}
	return nil
}

// maxPlanRoundingText bounds each name and type a rounding record carries. A
// PostgreSQL identifier is at most 63 bytes and a MySQL one 64, so a qualified
// name or a type spelled with its modifiers fits well inside it.
const maxPlanRoundingText = 512

// validateRoundings refuses a rounding record that does not name a column and
// both of its types, or whose text holds a control character. A PostgreSQL
// quoted identifier can hold one, so this refuses the plan of a narrowing on
// such a table or column, deliberately: `kubectl ptah plan` prints each record
// for review, and a record the operator accepts is one it can print as it is.
// The records decide nothing else: Ptah checks them against the plan's
// statements when it reads the plan back, and the Apply reads the rows again.
func validateRoundings(plan PlanFile) error {
	for index, rounding := range plan.Roundings {
		for _, text := range []string{rounding.Table, rounding.Column, rounding.HeldType, rounding.DeclaredType} {
			if strings.TrimSpace(text) == "" || !planRoundingText(text) {
				return fmt.Errorf("plan rounding %d does not name a column and both of its types", index)
			}
		}
		if rounding.Collation != "" && !planRoundingText(rounding.Collation) {
			return fmt.Errorf("plan rounding %d names an invalid collation", index)
		}
	}
	return nil
}

// planRoundingText reports whether text is a bounded line with no control
// character.
func planRoundingText(text string) bool {
	return len(text) <= maxPlanRoundingText && utf8.ValidString(text) &&
		!strings.ContainsFunc(text, unicode.IsControl)
}

// planIdentifier is the shape a table or column name may take here. It is
// deliberately narrow: these names are read back into messages and metrics, and
// a plan is a document another process wrote.
func planIdentifier(name string) bool {
	if name == "" || len(name) > 128 {
		return false
	}
	return planIdentifierPattern.MatchString(name)
}

var planIdentifierPattern = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_$]*$`)

func conservativelyDestructiveDDL(statement, dialect string) bool {
	tokens := sqlKeywordTokens(statement, dialect)
	for _, token := range tokens {
		if token == "DROP" || token == "TRUNCATE" {
			return true
		}
	}
	return hasSQLTokenSequence(tokens, "DISABLE", "ROW", "LEVEL", "SECURITY") ||
		hasSQLTokenSequence(tokens, "DELETE", "FROM", "PG_ENUM") ||
		hasSQLTokenSequence(tokens, "ALTER", "COLUMN") && hasSQLToken(tokens, "TYPE") ||
		hasSQLTokenSequence(tokens, "MODIFY", "COLUMN") ||
		hasSQLTokenSequence(tokens, "CHANGE", "COLUMN") ||
		rewritesPartitioning(tokens)
}

// rewritesPartitioning reports a MySQL or MariaDB ALTER TABLE that rewrites a
// table's partitioning: REMOVE PARTITIONING and PARTITION BY copy every row
// into a new layout, and REORGANIZE and COALESCE PARTITION copy the rows of
// the partitions they take, as ADD PARTITION PARTITIONS does to HASH and KEY
// partitions. Ptah rates the ones it plans a warning, since the rows are kept,
// but each one holds writes to the table while it runs, and a row no new
// partition takes fails the statement part way. So a plan that holds one needs
// the same approval as a plan that drops something. PARTITION BY counts only
// beside ALTER TABLE: in a CREATE TABLE it shapes a new table, and in a window
// function it partitions a query's rows. The two are matched anywhere in the
// statement, so a routine whose body holds an ALTER TABLE and a window function
// is rated destructive too. That is deliberate: like the rule for DROP, a match
// that is too wide asks for an approval and changes nothing else.
func rewritesPartitioning(tokens []string) bool {
	return hasSQLTokenSequence(tokens, "REMOVE", "PARTITIONING") ||
		hasSQLTokenSequence(tokens, "REORGANIZE", "PARTITION") ||
		hasSQLTokenSequence(tokens, "COALESCE", "PARTITION") ||
		hasSQLTokenSequence(tokens, "ADD", "PARTITION", "PARTITIONS") ||
		hasSQLTokenSequence(tokens, "ALTER", "TABLE") && hasSQLTokenSequence(tokens, "PARTITION", "BY")
}

func hasSQLToken(tokens []string, wanted string) bool {
	for _, token := range tokens {
		if token == wanted {
			return true
		}
	}
	return false
}

func hasSQLTokenSequence(tokens []string, sequence ...string) bool {
	if len(sequence) == 0 || len(tokens) < len(sequence) {
		return false
	}
	for start := 0; start <= len(tokens)-len(sequence); start++ {
		matched := true
		for offset, wanted := range sequence {
			if tokens[start+offset] != wanted {
				matched = false
				break
			}
		}
		if matched {
			return true
		}
	}
	return false
}

func credentialBearingPrincipalDDL(statement, dialect string) bool {
	tokens := sqlKeywordTokens(statement, dialect)
	for index, token := range tokens {
		if token == "SET" && index+1 < len(tokens) && tokens[index+1] == "PASSWORD" {
			return true
		}
		if token != "GRANT" {
			continue
		}
		for identified := index + 1; identified < len(tokens); identified++ {
			if tokens[identified] == "IDENTIFIED" && identified+1 < len(tokens) &&
				(tokens[identified+1] == "BY" || tokens[identified+1] == "WITH") {
				return true
			}
		}
	}
	principalDDL := false
	for index, token := range tokens {
		if token != "CREATE" && token != "ALTER" {
			continue
		}
		limit := index + 5
		if limit > len(tokens) {
			limit = len(tokens)
		}
		for _, candidate := range tokens[index+1 : limit] {
			if candidate == "ROLE" || candidate == "USER" {
				principalDDL = true
				break
			}
		}
	}
	if !principalDDL {
		return false
	}
	for _, token := range tokens {
		if token == "PASSWORD" || token == "IDENTIFIED" {
			return true
		}
	}
	return false
}

// statementBoundary is the token the lexer emits where one statement ends and
// the next begins, around a dollar-quoted body, and between two readings of the
// same statement. No keyword is spelled that way, so no sequence a classifier
// looks for can match across one.
const statementBoundary = ";"

// sqlKeywordTokens reads the keywords of one plan statement under every
// interpretation the server might apply to it.
//
// Both engines can read the same bytes two ways, depending on a setting the plan
// document does not carry. MySQL and MariaDB honor a backslash escape in a quoted
// string unless SQL_MODE has NO_BACKSLASH_ESCAPES; PostgreSQL honors one in an
// ordinary string only while standard_conforming_strings is off. A safety
// classifier must see the keywords either reading exposes. Otherwise a quote the
// server reads as closed hides the rest of the statement from the operator: a
// quoted principal hides IDENTIFIED, and a quoted default hides DROP or SECURITY
// DEFINER.
func sqlKeywordTokens(statement, dialect string) []string {
	tokens := sqlKeywordTokensWithEscapes(statement, dialect, false)
	tokens = append(tokens, statementBoundary)
	return append(tokens, sqlKeywordTokensWithEscapes(statement, dialect, true)...)
}

func sqlKeywordTokensWithEscapes(statement, dialect string, backslashEscapes bool) []string {
	mysql := mysqlDialect(dialect)
	var tokens []string
	for index := 0; index < len(statement); {
		switch {
		case statement[index] == '\'':
			// PostgreSQL reads backslash escapes in an E'' string whatever
			// standard_conforming_strings says.
			escapes := backslashEscapes || !mysql && escapeStringPrefix(statement, index)
			index = skipSQLQuoted(statement, index, '\'', escapes)
		case statement[index] == '"':
			// A PostgreSQL identifier never takes a backslash escape.
			index = skipSQLQuoted(statement, index, '"', backslashEscapes && mysql)
		case statement[index] == '`' && mysql:
			// A backtick quotes an identifier in MySQL. In PostgreSQL it is an
			// operator character, and reading it as a quote would hide what
			// follows it.
			index = skipSQLQuoted(statement, index, '`', backslashEscapes)
		case statement[index] == ';':
			tokens = append(tokens, statementBoundary)
			index++
		case mysql && statement[index] == '#':
			index = skipSQLLineComment(statement, index+1)
		case startsDashComment(statement, index, dialect):
			index = skipSQLLineComment(statement, index+2)
		case !mysql && dollarQuoteTagEnd(statement, index) > index:
			var body []string
			body, index = dollarQuotedTokens(statement, index, dialect, backslashEscapes)
			tokens = append(tokens, statementBoundary)
			tokens = append(tokens, body...)
			tokens = append(tokens, statementBoundary)
		case !mysql && index+1 < len(statement) && statement[index:index+2] == "/*":
			end, closed := skipNestedBlockComment(statement, index)
			if !closed {
				return tokens
			}
			index = end
		case index+1 < len(statement) && statement[index:index+2] == "/*":
			if end := strings.Index(statement[index+2:], "*/"); end >= 0 {
				comment := statement[index+2 : index+2+end]
				if body, executable := mysqlExecutableComment(comment, dialect); executable {
					tokens = append(tokens, sqlKeywordTokensWithEscapes(body, dialect, backslashEscapes)...)
				}
				index += 2 + end + 2
			} else {
				return tokens
			}
		case asciiKeywordCharacter(statement[index]):
			start := index
			// A word continues through the digits, dollar signs and non-ASCII
			// bytes both engines accept inside an unquoted identifier, so
			// grant2 or owner$id is read as the name it is rather than as the
			// keyword it starts with.
			for index < len(statement) && identifierCharacter(statement[index]) {
				index++
			}
			tokens = append(tokens, strings.ToUpper(statement[start:index]))
		default:
			index++
		}
	}
	return tokens
}

// escapeStringPrefix reports whether the quote at index opens a PostgreSQL
// escape string: E'...' or e'...', where the E is a word of its own.
func escapeStringPrefix(statement string, index int) bool {
	if index < 1 || statement[index-1] != 'E' && statement[index-1] != 'e' {
		return false
	}
	return index < 2 || !identifierCharacter(statement[index-2])
}

// dollarQuoteTagEnd returns the offset just past the PostgreSQL dollar-quote
// delimiter that starts at index -- $$ or $tag$ -- and index itself where none
// does. A dollar sign inside a word belongs to the word, and $1 is a parameter.
func dollarQuoteTagEnd(statement string, index int) int {
	if statement[index] != '$' || index > 0 && identifierCharacter(statement[index-1]) {
		return index
	}
	for end := index + 1; end < len(statement); end++ {
		switch character := statement[end]; {
		case character == '$':
			return end + 1
		case asciiKeywordCharacter(character) || character >= 0x80:
		case character >= '0' && character <= '9' && end > index+1:
		default:
			return index
		}
	}
	return index
}

// dollarQuotedTokens reads a dollar-quoted body as SQL of its own.
//
// A body is a function or a DO block, and a DO block runs as soon as it is
// applied, so its keywords stay visible. Reading it separately is what keeps a
// quote or a comment inside it from swallowing the clauses after it: in
//
//	AS $$ SELECT 1 -- ' $$ SECURITY DEFINER
//
// the server reads the body as one string, and a lexer that did not would lose
// SECURITY DEFINER inside a comment that ends with the line.
func dollarQuotedTokens(statement string, index int, dialect string, backslashEscapes bool) ([]string, int) {
	bodyStart := dollarQuoteTagEnd(statement, index)
	tag := statement[index:bodyStart]
	length := strings.Index(statement[bodyStart:], tag)
	if length < 0 {
		// Unterminated, the body runs to the end of the statement, and its
		// words are read rather than dropped.
		return sqlKeywordTokensWithEscapes(statement[bodyStart:], dialect, backslashEscapes), len(statement)
	}
	body := statement[bodyStart : bodyStart+length]
	return sqlKeywordTokensWithEscapes(body, dialect, backslashEscapes), bodyStart + length + len(tag)
}

// skipNestedBlockComment skips a PostgreSQL block comment, which nests. Ending
// it at the first */ would read the rest of an outer comment as SQL, where a
// quote in it could hide the statement's real clauses.
func skipNestedBlockComment(statement string, start int) (int, bool) {
	depth := 0
	for index := start; index+1 < len(statement); {
		switch statement[index : index+2] {
		case "/*":
			depth++
			index += 2
		case "*/":
			depth--
			index += 2
			if depth == 0 {
				return index, true
			}
		default:
			index++
		}
	}
	return len(statement), false
}

func mysqlExecutableComment(comment, dialect string) (string, bool) {
	if !mysqlDialect(dialect) {
		return "", false
	}
	body := ""
	switch {
	case strings.HasPrefix(comment, "!"):
		body = comment[1:]
	case len(comment) >= 2 && (comment[0] == 'M' || comment[0] == 'm') && comment[1] == '!':
		body = comment[2:]
	default:
		return "", false
	}
	body = strings.TrimLeft(body, " \t\r\n")
	for len(body) > 0 && body[0] >= '0' && body[0] <= '9' {
		body = body[1:]
	}
	return strings.TrimLeft(body, " \t\r\n"), true
}

func skipSQLQuoted(statement string, start int, quote byte, backslashEscapes bool) int {
	for index := start + 1; index < len(statement); index++ {
		if backslashEscapes && statement[index] == '\\' && index+1 < len(statement) {
			index++
			continue
		}
		if statement[index] != quote {
			continue
		}
		if index+1 < len(statement) && statement[index+1] == quote {
			index++
			continue
		}
		return index + 1
	}
	return len(statement)
}

func startsDashComment(statement string, index int, dialect string) bool {
	if index+1 >= len(statement) || statement[index:index+2] != "--" {
		return false
	}
	if !mysqlDialect(dialect) {
		return true
	}
	// MySQL and MariaDB require a whitespace or control byte after the
	// second dash. An absent follower is not a comment introducer.
	if index+2 >= len(statement) {
		return false
	}
	next := statement[index+2]
	return next <= ' ' || next == 0x7f
}

// skipSQLLineComment returns the offset after the line ending that closes a
// comment whose body starts at from.
func skipSQLLineComment(statement string, from int) int {
	for index := from; index < len(statement); index++ {
		if statement[index] != '\r' && statement[index] != '\n' {
			continue
		}
		if statement[index] == '\r' && index+1 < len(statement) && statement[index+1] == '\n' {
			return index + 2
		}
		return index + 1
	}
	return len(statement)
}

func mysqlDialect(dialect string) bool {
	dialect = strings.ToLower(strings.TrimSpace(dialect))
	return dialect == "mysql" || dialect == "mariadb"
}

func asciiKeywordCharacter(character byte) bool {
	return character >= 'a' && character <= 'z' || character >= 'A' && character <= 'Z' || character == '_'
}

func identifierCharacter(character byte) bool {
	return asciiKeywordCharacter(character) || character >= '0' && character <= '9' || character == '$' ||
		character >= 0x80
}

func decodeJSON(data []byte, target any, strict bool) error {
	decoder := json.NewDecoder(bytes.NewReader(data))
	if strict {
		decoder.DisallowUnknownFields()
	}
	if err := decoder.Decode(target); err != nil {
		return err
	}
	if decoder.More() {
		return fmt.Errorf("multiple JSON values")
	}
	var trailing any
	if err := decoder.Decode(&trailing); err == nil {
		return fmt.Errorf("multiple JSON values")
	} else if err != io.EOF {
		return fmt.Errorf("invalid trailing JSON: %w", err)
	}
	return nil
}

func validDigest(value string) bool {
	if !strings.HasPrefix(value, "sha256:") || len(value) != len("sha256:")+64 {
		return false
	}
	for _, char := range value[len("sha256:"):] {
		if (char < '0' || char > '9') && (char < 'a' || char > 'f') {
			return false
		}
	}
	return true
}

func knownSeverity(value string) bool {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "safe", "info", "warning", "error", "destructive":
		return true
	default:
		return false
	}
}

// dialectMatches reports whether dialect may appear where engine is expected.
// engine is a configured engine, or the dialect a plan's manifest recorded:
// pkg/planread holds a stored document to its manifest's dialect, so every
// dialect Ptah writes has to match itself. Engine mysql covers a MariaDB
// server, whose documents say mariadb; a manifest that says mariadb takes a
// document that says the same.
func dialectMatches(engine, dialect string) bool {
	engine = strings.ToLower(strings.TrimSpace(engine))
	dialect = strings.ToLower(strings.TrimSpace(dialect))
	switch engine {
	case "postgresql", "postgres":
		return dialect == "postgres" || dialect == "postgresql"
	case "mysql":
		return dialect == "mysql" || dialect == "mariadb"
	case "mariadb":
		return dialect == "mariadb"
	default:
		return false
	}
}
