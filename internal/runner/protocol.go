package runner

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/stokaro/ptah-operator/internal/dataplane"
	"github.com/stokaro/ptah-operator/internal/ocireference"
	"github.com/stokaro/ptah-operator/internal/plancontract"
)

const (
	// ProtocolVersion is what binds the runner into a plan and its approval.
	// The runner image is built from the operator's own source and ships with
	// every manager release, so its digest is recorded and not bound: a patch
	// release of the operator keeps every pending approval. This number is
	// what stands for the runner instead, and it must change whenever the
	// runner's side of the contract does -- the arguments and environment it
	// accepts, any check it enforces inside the Pod before or around the
	// executor, and the result frame it returns. A change to runner
	// enforcement that keeps this number lets an approval granted under the
	// old checks run under the new ones.
	//
	// hack/verifyrunnerprotocol, under make verify-source, holds this number
	// to the source the runner is built from: it refuses a source change that
	// keeps the number, unless support/runner-protocol.json declares why the
	// contract stayed the same. Every Job names this number in
	// EnvRunnerProtocolVersion, and a runner of another protocol refuses it.
	//
	// Version 1 is the protocol the first tagged release speaks, the Plan
	// payload seal included: a Plan Job refuses to start its executor without
	// a well-formed manager public key (EnvPlanSealPublicKey), and
	// Result.Stdout carries the plan sealed to it. The versions before it
	// counted commits nobody installed, and were reset to 1 ahead of that tag.
	ProtocolVersion = 1

	// JSON escaping can expand a bounded plan payload. This shared cap includes
	// the worst-case expansion plus fixed result-envelope headroom.
	DefaultMaxFrameBytes int64 = plancontract.MaxResultPayloadBytes

	frameHeader = "PTAH_RUNNER_RESULT_V1 "
	frameFooter = "\nPTAH_RUNNER_RESULT_END_V1"
)

var (
	ErrFrameNotFound  = errors.New("ptah runner result frame not found")
	ErrMalformedFrame = errors.New("malformed ptah runner result frame")
	ErrFrameTooLarge  = errors.New("ptah runner result frame exceeds the configured limit")
	// ErrIncompleteFrame marks a frame the log ends inside. Every rejection
	// wrapping it is also ErrMalformedFrame, and its message is unchanged; what
	// it adds is that the bytes may simply not have arrived yet (#154).
	ErrIncompleteFrame = errors.New("ptah runner result frame has not finished arriving")
)

// incompleteFrameError is a malformed-frame rejection that describes a log
// ending inside a frame. It reads exactly as the malformed rejection always has.
type incompleteFrameError struct{ reason string }

func (e incompleteFrameError) Error() string { return ErrMalformedFrame.Error() + ": " + e.reason }

func (e incompleteFrameError) Is(target error) bool {
	return target == ErrMalformedFrame || target == ErrIncompleteFrame
}

// MayStillArrive reports whether a parse failure could be the log being read
// before the runner's output reached it, rather than output that is wrong.
//
// The runner writes its frame in one write as its last output, but the
// container runtime copies that output into the log asynchronously, and a
// terminated container does not promise the copy has finished. A read in that
// window ends inside the frame or before it. Every other rejection describes
// bytes that are present and wrong, and reading them again changes nothing.
func MayStillArrive(err error) bool {
	return errors.Is(err, ErrIncompleteFrame) || errors.Is(err, ErrFrameNotFound)
}

// Operation is one of the fixed operations understood by the runner.
type Operation string

const (
	OperationResolve Operation = "resolve"
	OperationVerify  Operation = "verify"
	OperationObserve Operation = "observe"
	OperationPlan    Operation = "plan"
	OperationApply   Operation = "apply"
	// OperationMigrationHistory reads the database's own migration history
	// against a migration artifact, and changes nothing.
	OperationMigrationHistory Operation = "migration-history"
	// OperationMigrationApply runs the pending migrations of a migration
	// artifact.
	OperationMigrationApply Operation = "migration-apply"
)

func (o Operation) Valid() bool {
	switch o {
	case OperationResolve, OperationVerify, OperationObserve, OperationPlan, OperationApply,
		OperationMigrationHistory, OperationMigrationApply:
		return true
	default:
		return false
	}
}

// Mutating reports whether an operation may change the database.
//
// A runner that predates an operation refuses it by name, which is what keeps
// an old executor from being asked to run migrations it cannot account for.
func (o Operation) Mutating() bool {
	switch o {
	case OperationApply, OperationMigrationApply:
		return true
	default:
		return false
	}
}

// PlanOutcome distinguishes an executable immutable plan from an exact
// read-only proof that the managed scope has no changes. It is explicit so an
// empty or truncated plan payload can never be mistaken for convergence.
//
// PlanOutcomeUndecided is a plan that changes nothing because Ptah could not
// decide some declared objects: the read did not describe their kind, so the
// plan neither creates them nor shows they exist. It proves no convergence,
// and Undecided names the objects. A manager that predates it refuses the
// frame as having no outcome it knows.
type PlanOutcome string

const (
	PlanOutcomeChanges   PlanOutcome = "Changes"
	PlanOutcomeNoChanges PlanOutcome = "NoChanges"
	PlanOutcomeUndecided PlanOutcome = "Undecided"
)

func (o PlanOutcome) Valid() bool {
	return o == PlanOutcomeChanges || o == PlanOutcomeNoChanges || o == PlanOutcomeUndecided
}

// MaxUndecidedBytes bounds the sentence a plan of undecided objects carries,
// which is what an Event keeps of a message.
const MaxUndecidedBytes = 512

// ResultError describes an operation-level failure without relying on Job
// process exit semantics. Message is always sanitized before framing.
type ResultError struct {
	Code    string `json:"code"`
	Message string `json:"message"`
	// UnseenObjects are the kinds of object a permission_denied read of a
	// MySQL target could not see, from dataplane's closed vocabulary, in its
	// order. It is absent on every other failure, and on a frame from a runner
	// that predates it, which reads as the plain permission_denied.
	UnseenObjects []string `json:"unseenObjects,omitempty"`
}

// TruncationMetadata records output that was drained but intentionally not
// retained. The child is never back-pressured by these limits.
type TruncationMetadata struct {
	Stdout             bool  `json:"stdout,omitempty"`
	StdoutBytesDropped int64 `json:"stdoutBytesDropped,omitempty"`
	Stderr             bool  `json:"stderr,omitempty"`
	StderrBytesDropped int64 `json:"stderrBytesDropped,omitempty"`
}

// DriftFindingSummary is the only per-category drift detail permitted across
// the runner boundary. Category names are a fixed machine vocabulary; raw
// object names, SQL, schema literals, and diff payloads are never included.
//
// ObservedDrift is the report's own verdict and does not imply a summary: a
// difference the report lists under no category is drift with no summaries, a
// zero count and a safe highest severity.
type DriftFindingSummary struct {
	Category string `json:"category"`
	Count    int32  `json:"count"`
	Severity string `json:"severity"`
}

// maxDriftFindings bounds the summaries one frame carries, as
// status.target.driftFindings bounds them. A report holds each category at
// most once, and every category without a kind fits under the bound, so the
// summaries are the complete report and their counts sum to
// DriftFindingCount. A report whose kinds take it past the bound is refused
// before it is framed.
const maxDriftFindings = 128

// DriftInventorySummary counts one kind of object on both sides of an
// observation's comparison. Kind is a stem or a feature kind, as the report
// wrote it. It carries no name, so it is as safe to frame as a finding's count.
type DriftInventorySummary struct {
	Kind     string `json:"kind"`
	Desired  int32  `json:"desired"`
	Observed int32  `json:"observed"`
}

// Result is the complete credential-free result emitted by ptah-runner.
type Result struct {
	ProtocolVersion int       `json:"protocolVersion"`
	Operation       Operation `json:"operation"`
	OperationID     string    `json:"operationId"`
	// ChildExitCode is -1 when the runner refused the operation before child dispatch.
	ChildExitCode        int    `json:"childExitCode"`
	Stdout               string `json:"stdout"`
	CoordinationDigest   string `json:"coordinationDigest,omitempty"`
	TargetIdentityDigest string `json:"targetIdentityDigest,omitempty"`
	// ShadowIdentityDigest is the credential-free identity of the shadow
	// database a migration drift check replays into, on the history read and
	// the Apply of a resource that asks for the check, and nowhere else.
	ShadowIdentityDigest     string                `json:"shadowIdentityDigest,omitempty"`
	VerificationPolicyDigest string                `json:"verificationPolicyDigest,omitempty"`
	DriftReportDigest        string                `json:"driftReportDigest,omitempty"`
	ObservedDialect          string                `json:"observedDialect,omitempty"`
	ObservedDrift            bool                  `json:"observedDrift,omitempty"`
	HighestDriftSeverity     string                `json:"highestDriftSeverity,omitempty"`
	DriftFindingCount        int32                 `json:"driftFindingCount,omitempty"`
	DriftFindings            []DriftFindingSummary `json:"driftFindings,omitempty"`
	// DriftInventory is the report's inventory, in kind order. A report
	// from a Ptah that does not count carries none.
	DriftInventory       []DriftInventorySummary `json:"driftInventory,omitempty"`
	ObservedArtifactType string                  `json:"observedArtifactType,omitempty"`
	ResolvedDigest       string                  `json:"resolvedDigest,omitempty"`
	ResolvedReference    string                  `json:"resolvedReference,omitempty"`
	ResolvedMediaType    string                  `json:"resolvedMediaType,omitempty"`
	ResolvedSize         int64                   `json:"resolvedSize,omitempty"`
	// ResolvedCommit and ResolvedContentDigest are what resolving a Git
	// source found: the commit its ref named, and the content digest of the
	// selected files there.
	ResolvedCommit        string `json:"resolvedCommit,omitempty"`
	ResolvedContentDigest string `json:"resolvedContentDigest,omitempty"`
	// ResolvedDownloadDigest is the digest of the bytes resolving an HTTPS or
	// an S3 source downloaded; ResolvedContentDigest is then the content
	// digest of the files it selected. A resolution names a commit or a
	// download, never both.
	ResolvedDownloadDigest string `json:"resolvedDownloadDigest,omitempty"`
	// ResolvedVersionID is the object version resolving an S3 source read:
	// the one the spec named, or the one the endpoint said it served. It is
	// empty for an object in a bucket that keeps no versions.
	ResolvedVersionID string `json:"resolvedVersionId,omitempty"`
	// ResolvedContentBytes is how much the selected files hold together,
	// which a source policy may bound.
	ResolvedContentBytes     int64       `json:"resolvedContentBytes,omitempty"`
	VerificationRequirements []string    `json:"verificationRequirements,omitempty"`
	PlanContentDigest        string      `json:"planContentDigest,omitempty"`
	PlanOutcome              PlanOutcome `json:"planOutcome,omitempty"`
	// Undecided names the declared objects a plan with PlanOutcomeUndecided
	// could not decide, each with Ptah's reason, cleaned as other free text is
	// and within MaxUndecidedBytes. It is set on that outcome and on nothing
	// else.
	Undecided string `json:"undecided,omitempty"`
	// UnmatchedExclude names the exclude selectors the plan's read was given
	// that matched no object in both of its reads, in the order Ptah lists
	// them, each a comma-separated part of a value the runner passed from the
	// resource's own spec, so nothing secret is in it. A successful plan
	// carries it, on every outcome; nothing else does. It holds at most
	// schemaselector.MaxItems, and UnmatchedExcludeOmitted counts the rest.
	UnmatchedExclude        []string `json:"unmatchedExclude,omitempty"`
	UnmatchedExcludeOmitted int      `json:"unmatchedExcludeOmitted,omitempty"`
	MutationStarted         bool     `json:"mutationStarted,omitempty"`
	Uncertain               bool     `json:"uncertain,omitempty"`
	// MigrationHistory is the history a migration-history operation read, and
	// MigrationRun the evidence a migration-apply operation left. Both are the
	// documents Ptah produced, validated before they were carried here: the
	// controller decides from the database's own account rather than from this
	// process's exit status.
	//
	// The run's log report names each entry the database refused with none of
	// its message, and a frame from a runner that predates it carries none.
	MigrationHistory *dataplane.MigrationStatusReport `json:"migrationHistory,omitempty"`
	MigrationRun     *dataplane.MigrationRunReport    `json:"migrationRun,omitempty"`
	// DriftAdvice is what the drift check a history read ran for the reviewer
	// found, or why it found nothing. Only a successful history read that was
	// asked for the check (EnvDriftAdviceNotAfter) and holds a shadow carries
	// it, and only when the history it read leaves something to run. It
	// carries what MigrationRun's drift summary carries, and no text.
	DriftAdvice *DriftAdvice `json:"driftAdvice,omitempty"`
	// ApplyFailure is where a schema Apply that sent a statement stopped, as
	// `schema apply --json` named it: the statement's position and the code
	// the database answered with, and none of its text. It is present only
	// beside the error that reading the report set, and a frame from a runner
	// that predates it carries none.
	ApplyFailure *dataplane.SchemaApplyFailure `json:"applyFailure,omitempty"`
	Error        *ResultError                  `json:"error,omitempty"`
	Truncation   *TruncationMetadata           `json:"truncation,omitempty"`
}

// ParseOptions optionally binds a parsed frame to the Job contract that
// created it. A frame is always held to ProtocolVersion.
type ParseOptions struct {
	MaxFrameBytes       int64
	ExpectedOperation   Operation
	ExpectedOperationID string
}

// MarshalFrame encodes a length- and digest-bound frame. The byte length and
// SHA-256 cover exactly the JSON payload bytes between the header and footer.
func MarshalFrame(result Result) ([]byte, error) {
	frame, _, err := marshalFrame(result)
	return frame, err
}

// marshalFrame is MarshalFrame, and also returns the payload digest the
// header declares, as "sha256:" and lowercase hex.
func marshalFrame(result Result) ([]byte, string, error) {
	if result.ProtocolVersion == 0 {
		result.ProtocolVersion = ProtocolVersion
	}
	if err := validateResult(result, ParseOptions{}); err != nil {
		return nil, "", err
	}

	payload, err := json.Marshal(result)
	if err != nil {
		return nil, "", fmt.Errorf("marshal runner result: %w", err)
	}
	if int64(len(payload)) > DefaultMaxFrameBytes {
		return nil, "", fmt.Errorf("%w: payload is %d bytes; maximum is %d", ErrFrameTooLarge, len(payload), DefaultMaxFrameBytes)
	}
	digest := sha256.Sum256(payload)
	header := fmt.Sprintf("%s%d %s\n", frameHeader, len(payload), hex.EncodeToString(digest[:]))

	frame := make([]byte, 0, len(header)+len(payload)+len(frameFooter)+1)
	frame = append(frame, header...)
	frame = append(frame, payload...)
	frame = append(frame, frameFooter...)
	frame = append(frame, '\n')
	return frame, "sha256:" + hex.EncodeToString(digest[:]), nil
}

func WriteFrame(w io.Writer, result Result) error {
	frame, err := MarshalFrame(result)
	if err != nil {
		return err
	}
	written, err := w.Write(frame)
	if err != nil {
		return err
	}
	if written != len(frame) {
		return io.ErrShortWrite
	}
	return nil
}

func ParseResult(logs []byte) (Result, error) {
	return ParseResultWithOptions(logs, ParseOptions{})
}

func ParseResultWithLimit(logs []byte, maxFrameBytes int64) (Result, error) {
	return ParseResultWithOptions(logs, ParseOptions{MaxFrameBytes: maxFrameBytes})
}

// ParseResultFor extracts a frame and verifies its operation binding.
func ParseResultFor(logs []byte, expectedOperation Operation, expectedOperationID string) (Result, error) {
	return ParseResultWithOptions(logs, ParseOptions{
		ExpectedOperation:   expectedOperation,
		ExpectedOperationID: expectedOperationID,
	})
}

// ParseResultWithOptions scans mixed Pod logs for complete valid frames. It
// ignores marker-like diagnostic text and returns the last valid frame.
//
// When no frame survives, the error says why the last candidate was rejected.
// The rejections are different failures with different answers -- a log read
// before the frame finished arriving, a build that wrote a frame this one will
// not accept, a payload that does not match its own digest -- and reporting all
// of them as one sentence leaves the reader to guess which happened. The
// reasons name structure and never payload text, so a frame carrying a
// credential cannot disclose it here.
func ParseResultWithOptions(logs []byte, options ParseOptions) (Result, error) {
	limit := options.MaxFrameBytes
	if limit <= 0 {
		limit = DefaultMaxFrameBytes
	}

	marker := []byte(frameHeader)
	searchAt := 0
	sawMarker := false
	sawOversized := false
	var last *Result
	var rejection error
	// A refusal a runner of another protocol wrote. It is reported only when
	// no frame of this protocol was found, and ahead of every other reason.
	var mismatch *ProtocolMismatchError
	searchBudget := maxFrameSearchBytes
	reject := func(reason string) { rejection = fmt.Errorf("%w: %s", ErrMalformedFrame, reason) }
	rejectIncomplete := func(reason string) { rejection = incompleteFrameError{reason: reason} }
	// A missing footer has two causes with different answers, and the absence
	// alone does not separate them. A log that simply ends was read before the
	// frame finished arriving. A log that runs on past the bound pushed the
	// footer out of reach of the scan. How much log follows the payload says
	// which, and it is structure, so it says so without quoting a byte of the
	// log.
	rejectUnclosed := func(payloadEnd int) {
		if len(logs)-payloadEnd <= maxInterleavedFrameBytes {
			rejectIncomplete("the log ends after the payload without the footer that closes it, so the frame never finished arriving")
		} else {
			reject("no footer closes the payload within the bound on log lines interleaved after it")
		}
	}

	for searchAt < len(logs) {
		relative := bytes.Index(logs[searchAt:], marker)
		if relative < 0 {
			break
		}
		sawMarker = true
		start := searchAt + relative
		headerStart := start + len(marker)
		headerEndRelative := bytes.IndexByte(logs[headerStart:], '\n')
		if headerEndRelative < 0 && len(logs)-headerStart <= 96 {
			rejectIncomplete("the frame header has no end of line within its bounds")
			searchAt = start + len(marker)
			continue
		}
		if headerEndRelative < 0 || headerEndRelative > 96 {
			reject("the frame header has no end of line within its bounds")
			searchAt = start + len(marker)
			continue
		}
		headerEnd := headerStart + headerEndRelative
		fields := bytes.Fields(logs[headerStart:headerEnd])
		if len(fields) != 2 {
			reject("the frame header does not carry a length and a digest")
			searchAt = start + len(marker)
			continue
		}

		payloadLength, err := strconv.ParseInt(string(fields[0]), 10, 64)
		if err != nil || payloadLength < 0 {
			reject("the frame header does not declare a length")
			searchAt = start + len(marker)
			continue
		}
		if payloadLength > limit {
			sawOversized = true
			searchAt = start + len(marker)
			continue
		}
		claimedDigest, err := hex.DecodeString(string(fields[1]))
		if err != nil || len(claimedDigest) != sha256.Size {
			reject("the frame header does not declare a SHA-256 digest")
			searchAt = start + len(marker)
			continue
		}

		declaredStart := headerEnd + 1
		if payloadLength > int64(len(logs)-declaredStart) {
			rejectIncomplete("the log ends before the length the frame header declares, so the frame never finished arriving")
			searchAt = start + len(marker)
			continue
		}
		if searchBudget <= 0 {
			// Whatever follows gets no search at all rather than half of one,
			// and the reader is told that is what happened.
			reject("the log presents more frame headers than one read will search")
			break
		}
		search := findFramePayload(logs, declaredStart, payloadLength, claimedDigest)
		// Charged after the fact, because what a search costs depends on the
		// length its header declared and on how far the next newline is. The
		// budget is therefore a bound on what is spent before the last search
		// rather than including it, and one search is bounded by the log.
		searchBudget -= search.examined
		if !search.found {
			// Nothing within reach hashes to what the header declares. A footer
			// closing any of it says the frame is all here and its payload is
			// wrong; no footer at all says the log was cut, or the footer sits
			// past the bound, which the payload the header points at reports.
			if search.closed {
				reject("the frame payload does not match the digest its header declares")
			} else {
				rejectUnclosed(declaredStart + int(payloadLength))
			}
			searchAt = start + len(marker)
			continue
		}
		payloadStart := search.start
		payloadEnd := payloadStart + int(payloadLength)
		if !search.closed {
			rejectUnclosed(payloadEnd)
			searchAt = start + len(marker)
			continue
		}
		payload := logs[payloadStart:payloadEnd]

		var result Result
		if err := json.Unmarshal(payload, &result); err != nil {
			reject("the frame payload is not a result document this build can decode")
			searchAt = start + len(marker)
			continue
		}
		if refusal, ok := foreignProtocolRefusal(payload, result, options); ok {
			mismatch = refusal
			searchAt = search.footerEnd
			continue
		}
		if err := validateResult(result, options); err != nil {
			rejection = err
			searchAt = start + len(marker)
			continue
		}
		copyOfResult := result
		last = &copyOfResult
		searchAt = search.footerEnd
	}

	if last != nil {
		return *last, nil
	}
	if mismatch != nil {
		return Result{}, mismatch
	}
	if sawOversized {
		return Result{}, ErrFrameTooLarge
	}
	if sawMarker {
		if rejection != nil {
			return Result{}, rejection
		}
		return Result{}, ErrMalformedFrame
	}
	return Result{}, ErrFrameNotFound
}

// maxFrameSearchBytes bounds the payload searching one parse will do across
// every frame header in a log, as a multiple of what a single frame may cost.
//
// The per-frame bounds are not a bound on the parse. Each header starts its own
// search over its own window, and the windows of successive headers overlap
// almost completely, so a log that presents many syntactically valid headers
// pays a window for each: 10 MiB of ninety-byte header lines is over a hundred
// thousand searches, gigabytes of walking on the reconcile worker that is
// reading the log. Runner logs carry whatever the child wrote, so a child can
// write those headers.
//
// Sixty-four windows is far past any real log. A runner writes one frame, and
// the diagnostics around it are lines rather than headers, so reaching this
// means the log is not one this parser can account for -- which is a verdict,
// not a wait. The budget is checked before a frame's search rather than during
// it, so each header gets a whole search or none: a partial search is how a
// bound turns a frame that is present into one reported missing.
const maxFrameSearchBytes = 64 * maxInterleavedFrameBytes

// maxInterleavedFrameBytes bounds how far a payload may sit from the header
// line that declares it, and how far past that payload the footer may sit.
// Something has to bound it, or a frame whose footer never arrives would scan
// the whole log for every marker-like line in it.
const maxInterleavedFrameBytes = 64 << 10

// MaxResultLogBytes is the shortest tail of an executor log that still holds
// every frame a reader of the whole log could have found in it.
//
// A frame is a header line, one payload line and a footer. The parser tolerates
// maxInterleavedFrameBytes of other output between the header and the payload,
// and the same again between the payload and the end of the log -- past that it
// stops looking and says so. So a findable frame begins no further from the end
// of the log than its own largest size plus twice that tolerance, and a reader
// that keeps this much of the tail refuses exactly what a reader of the whole
// log refuses.
//
// It is a floor as much as a bound: keeping less would turn a result the
// executor really wrote into one nobody can read, which is worse than the cost
// of keeping it.
const MaxResultLogBytes = DefaultMaxFrameBytes +
	2*maxInterleavedFrameBytes +
	int64(len(frameHeader)+len(frameFooter)) + maxFrameHeaderFieldBytes

// maxFrameHeaderFieldBytes covers the two fields the header line carries after
// its marker: a decimal payload length and a hex digest, with the space and the
// newline around them.
const maxFrameHeaderFieldBytes = 20 + 1 + 64 + 1

// framePayloadSearch is what a scan for a frame's payload settled on.
type framePayloadSearch struct {
	// start is where the payload begins, and footerEnd one past the footer
	// that closes it. Both are set only when found and closed are both true.
	start     int
	footerEnd int
	// found reports that a candidate's bytes hash to the digest the header
	// declares. Nothing else identifies the payload.
	found bool
	// examined is how far past declaredStart this search read, which is what
	// it cost. It is set whatever the outcome.
	examined int
	// closed reports that a footer closes the payload found -- or, when none
	// was found, that a footer closes the position the header's own length
	// points at, which says the frame finished arriving even though its payload
	// is not the one declared.
	closed bool
}

// findFramePayload locates the payload of a frame whose header declares
// payloadLength bytes hashing to claimedDigest.
//
// The payload is not required to sit against the header line, for the reason
// the footer is not required to sit against the payload: a container log is
// line-oriented, and the kubelet has merged standard error into standard output
// by the time a line is read, so a diagnostic the runner wrote microseconds
// earlier lands inside the frame it was explaining. After the payload that was
// already tolerated. Ahead of it, it stayed fatal -- the parser took the payload
// by position, hashed a diagnostic, found no footer where the declared length
// happened to land, and reported a frame still arriving for a log where nothing
// was still arriving (seen three times in acceptance, on the custom-CA
// rejection both fixes were found on).
//
// The digest the header declares is what identifies the payload, and it is the
// only thing that does. Each complete line that could begin the payload is
// tried and the one whose bytes hash to that digest is it, so a candidate that
// merely sits where a payload could is accepted only when it is the payload.
// Only complete lines may be skipped: a partial one means the log was cut,
// which is what the footer exists to catch. The bound on interleaving after the
// payload bounds how far this scan looks.
//
// What bounds the work it does is the payload's own shape. MarshalFrame writes
// what json.Marshal returned, which escapes every control character, so the
// payload carries no newline of its own and the newline that ends it is the one
// the footer begins with: the payload is exactly one line, of exactly the length
// the header declares. A candidate whose line is any other length is therefore
// not the payload, and saying so costs the search for that one newline instead
// of a hash of the declared length. Together those searches read each byte of
// the window once, and only lines of exactly the declared length are hashed, so
// at most a window's worth of bytes is -- whatever the declared length is, and
// however many lines the log interleaved. Bounding the candidates themselves
// would be the wrong bound: the excluded candidate is as likely to be the
// payload as any other, and refusing to look at it turns a frame that is all
// there into a frame reported as still arriving.
func findFramePayload(
	logs []byte, declaredStart int, payloadLength int64, claimedDigest []byte,
) (search framePayloadSearch) {
	// Named, because the cost below is recorded on the way out and a deferred
	// write to a local would land after the value was already copied.
	// Everything below reads forward from declaredStart, so the furthest byte
	// any of it reached is what the search cost. The caller charges that to the
	// budget it keeps across headers: charging a fixed window instead would
	// undercount by the declared length and by a newline-free tail, which are
	// exactly what a log can be made of.
	furthest := declaredStart
	defer func() { search.examined = furthest - declaredStart }()
	limit := declaredStart + maxInterleavedFrameBytes
	if limit > len(logs) {
		limit = len(logs)
	}
	footers := newFooterScan(logs, declaredStart, payloadLength)
	if footers.limit > furthest {
		furthest = footers.limit
	}
	for candidate := declaredStart; candidate <= limit; {
		lineEndRelative := bytes.IndexByte(logs[candidate:], '\n')
		if lineEndRelative < 0 {
			furthest = len(logs)
			break
		}
		if candidate+lineEndRelative > furthest {
			furthest = candidate + lineEndRelative
		}
		if int64(lineEndRelative) == payloadLength {
			payloadEnd := candidate + int(payloadLength)
			actualDigest := sha256.Sum256(logs[candidate:payloadEnd])
			if bytes.Equal(claimedDigest, actualDigest[:]) {
				search.start = candidate
				search.found = true
				search.footerEnd, search.closed = frameFooterEnd(logs, payloadEnd)
				return search
			}
			// The digest says this line is not the payload. A footer closing it
			// still says the writer finished, which is what separates a frame
			// carrying the wrong bytes from one whose bytes have not all
			// arrived. Only a line of the declared length is asked, so this
			// costs a scan per plausible payload rather than per log line.
			if !search.closed && footers.closes(payloadEnd) {
				search.closed = true
			}
		}
		candidate += lineEndRelative + 1
	}
	return search
}

// frameFooterEnd finds the end of the footer that closes a payload, and reports
// whether the frame is closed at all.
//
// The footer is not required to sit against the payload. A container log is
// line-oriented and carries two streams: the runner writes the whole frame in
// one call to standard output, and the kubelet still stores it as one entry per
// line, merged with standard error by the time each line was read. A
// diagnostic the runner wrote microseconds earlier therefore lands between the
// payload and the footer often enough to matter -- measured twice on Kubernetes
// 1.37, and reproduced in a retained lab, where the refusal text of a custom-CA
// rejection sat inside the frame it was explaining.
//
// Skipping those lines costs no integrity. The payload is taken by the length
// the header declares and checked against the digest the header carries, so
// what the footer adds is proof that the writer finished rather than proof of
// what it wrote. Only complete lines may be skipped: a partial line means the
// log was cut, which is exactly what the footer exists to catch.
func frameFooterEnd(logs []byte, payloadEnd int) (int, bool) {
	footer := []byte(frameFooter)
	if bytes.HasPrefix(logs[payloadEnd:], footer) {
		return payloadEnd + len(footer), true
	}
	if payloadEnd >= len(logs) || logs[payloadEnd] != '\n' {
		return 0, false
	}
	limit := payloadEnd + maxInterleavedFrameBytes
	if limit > len(logs) {
		limit = len(logs)
	}
	// Every skipped line ends in a newline, and the footer is recognized at the
	// newline that begins it, so the scan walks line starts rather than bytes.
	for lineStart := payloadEnd + 1; lineStart < limit; {
		lineEndRelative := bytes.IndexByte(logs[lineStart:limit], '\n')
		if lineEndRelative < 0 {
			return 0, false
		}
		lineEnd := lineStart + lineEndRelative
		if bytes.HasPrefix(logs[lineEnd:], footer) {
			return lineEnd + len(footer), true
		}
		lineStart = lineEnd + 1
	}
	return 0, false
}

// footerScan answers, for each payload end the search tries, whether a footer
// closes it -- without starting the window again for every one.
//
// Asking frameFooterEnd per candidate is linear per question and quadratic over
// a log that offers many of them: a header declaring a one-byte payload
// followed by 64 KiB of two-byte lines gives 32768 candidates of exactly that
// length, each walking the rest of the window line by line. Runner logs are
// unbounded and carry whatever the child wrote, so that shape is reachable
// rather than theoretical, and it blocks the reconcile worker that is reading
// the log.
//
// Payload ends only ever move forward, so the footer search can move forward
// with them and read the window once. Each position is a complete line by
// construction: the payload end of a candidate the search asks about is a
// newline, and a footer begins at one, so everything between them is
// newline-delimited -- which is the same thing frameFooterEnd establishes by
// walking.
type footerScan struct {
	logs  []byte
	limit int // one past the furthest byte a footer of this frame could occupy
	at    int // the footer's leading newline at or after the last question, or -1
}

// newFooterScan looks only where a footer of this frame could sit: a payload
// begins within the interleave bound of the header, runs the declared length,
// and its footer sits within that bound again. Searching to the end of the log
// instead would make one abusive header cost the whole log.
func newFooterScan(logs []byte, from int, payloadLength int64) *footerScan {
	scan := &footerScan{logs: logs, at: -1}
	limit := from + 2*maxInterleavedFrameBytes + int(payloadLength) + len(frameFooter)
	if limit > len(logs) {
		limit = len(logs)
	}
	scan.limit = limit
	if found := bytes.Index(logs[from:limit], []byte(frameFooter)); found >= 0 {
		scan.at = from + found
	}
	return scan
}

// closes reports whether a footer sits at payloadEnd, or within the interleave
// bound after it. Questions arrive in increasing order of payloadEnd, and the
// cursor never goes back.
func (s *footerScan) closes(payloadEnd int) bool {
	footer := []byte(frameFooter)
	for s.at >= 0 && s.at < payloadEnd {
		found := bytes.Index(s.logs[s.at+1:s.limit], footer)
		if found < 0 {
			s.at = -1
			return false
		}
		s.at += 1 + found
	}
	return s.at >= 0 && s.at-payloadEnd < maxInterleavedFrameBytes
}

func validateResult(result Result, options ParseOptions) error {
	if result.ProtocolVersion != ProtocolVersion {
		return fmt.Errorf(
			"%w: protocol version binding mismatch: got %d, expected %d",
			ErrMalformedFrame,
			result.ProtocolVersion,
			ProtocolVersion,
		)
	}
	if !result.Operation.Valid() {
		return fmt.Errorf("%w: unsupported operation %q", ErrMalformedFrame, result.Operation)
	}
	if result.OperationID == "" {
		return fmt.Errorf("%w: missing operation ID", ErrMalformedFrame)
	}
	if len(result.OperationID) > 256 || hasControlCharacter(result.OperationID) {
		return fmt.Errorf("%w: invalid operation ID", ErrMalformedFrame)
	}
	if result.ChildExitCode < -1 {
		return fmt.Errorf("%w: invalid child exit code", ErrMalformedFrame)
	}
	if result.Error != nil && (result.Error.Code == "" || result.Error.Message == "") {
		return fmt.Errorf("%w: incomplete error metadata", ErrMalformedFrame)
	}
	if result.Error != nil && result.Error.UnseenObjects != nil {
		if result.Error.Code != string(dataplane.TargetPermissionDenied) {
			return fmt.Errorf("%w: unseen objects on a failure other than permission_denied", ErrMalformedFrame)
		}
		if err := dataplane.ValidateUnseenObjects(result.Error.UnseenObjects); err != nil {
			return fmt.Errorf("%w: the unseen objects list %v", ErrMalformedFrame, err)
		}
	}
	if result.Truncation != nil {
		stdoutValid := result.Truncation.Stdout == (result.Truncation.StdoutBytesDropped > 0)
		stderrValid := result.Truncation.Stderr == (result.Truncation.StderrBytesDropped > 0)
		if !stdoutValid || !stderrValid || (!result.Truncation.Stdout && !result.Truncation.Stderr) {
			return fmt.Errorf("%w: invalid truncation metadata", ErrMalformedFrame)
		}
	}
	if result.Error != nil && (result.Error.Code == CodeInvalidOCIAccess || result.Error.Code == CodeInvalidGitAccess ||
		result.Error.Code == CodeInvalidHTTPSAccess || result.Error.Code == CodeInvalidS3Access) {
		preChildOperation := result.Operation == OperationResolve || result.Operation == OperationVerify
		expected := Result{
			ProtocolVersion: result.ProtocolVersion,
			Operation:       result.Operation,
			OperationID:     result.OperationID,
			ChildExitCode:   -1,
			Error:           result.Error,
		}
		if !preChildOperation || !reflect.DeepEqual(result, expected) {
			return fmt.Errorf("%w: invalid source access result lacks an exact pre-child binding", ErrMalformedFrame)
		}
	}
	if result.Error == nil {
		if result.ChildExitCode != 0 {
			return fmt.Errorf("%w: successful result has a nonzero child exit code", ErrMalformedFrame)
		}
		if result.Truncation != nil {
			return fmt.Errorf("%w: successful result carries truncated output", ErrMalformedFrame)
		}
		if result.Operation == OperationApply && (!result.MutationStarted || result.Uncertain) {
			return fmt.Errorf("%w: successful apply lacks an exact completed mutation", ErrMalformedFrame)
		}
	}
	if result.Uncertain && !result.MutationStarted {
		return fmt.Errorf("%w: uncertain result without a mutation attempt", ErrMalformedFrame)
	}
	if !result.Operation.Mutating() && (result.MutationStarted || result.Uncertain) {
		return fmt.Errorf("%w: mutation metadata on a read-only operation", ErrMalformedFrame)
	}
	if result.Operation != OperationPlan && result.Stdout != "" {
		return fmt.Errorf("%w: non-plan result carries protected native output", ErrMalformedFrame)
	}
	if operationNeedsDatabase(result.Operation) && result.Error == nil && result.CoordinationDigest == "" {
		return fmt.Errorf("%w: successful database result lacks a coordination digest", ErrMalformedFrame)
	}
	for name, digest := range map[string]string{
		"coordination":        result.CoordinationDigest,
		"target identity":     result.TargetIdentityDigest,
		"shadow identity":     result.ShadowIdentityDigest,
		"verification policy": result.VerificationPolicyDigest,
		"drift report":        result.DriftReportDigest,
		"resolved source":     result.ResolvedDigest,
		"resolved download":   result.ResolvedDownloadDigest,
		"plan content":        result.PlanContentDigest,
	} {
		if digest != "" && !validProtocolDigest(digest) {
			return fmt.Errorf("%w: invalid %s digest", ErrMalformedFrame, name)
		}
	}
	remoteResolution := result.ResolvedCommit != "" || result.ResolvedContentDigest != "" || result.ResolvedDownloadDigest != ""
	if result.ResolvedContentBytes < 0 || (result.ResolvedContentBytes != 0 && !remoteResolution) {
		return fmt.Errorf("%w: content size without a Git, HTTPS or S3 resolution", ErrMalformedFrame)
	}
	if result.ResolvedCommit != "" && result.ResolvedDownloadDigest != "" {
		return fmt.Errorf("%w: a resolution names both a commit and a download", ErrMalformedFrame)
	}
	if result.ResolvedVersionID != "" && (result.ResolvedDownloadDigest == "" ||
		len(result.ResolvedVersionID) > maxResolvedVersionIDBytes || !resolvedVersionID.MatchString(result.ResolvedVersionID)) {
		return fmt.Errorf("%w: an object version without a download, or not 1 to %d bytes of printable ASCII", ErrMalformedFrame, maxResolvedVersionIDBytes)
	}
	if result.Operation == OperationResolve {
		switch {
		case result.Error != nil:
		case result.ResolvedDownloadDigest != "":
			if !validProtocolDigest(result.ResolvedContentDigest) {
				return fmt.Errorf("%w: successful HTTPS resolution lacks a content digest", ErrMalformedFrame)
			}
			if result.ResolvedReference != "" || result.ResolvedMediaType != "" || result.ResolvedDigest != "" || result.ResolvedSize != 0 {
				return fmt.Errorf("%w: HTTPS resolution carries OCI descriptor metadata", ErrMalformedFrame)
			}
		case remoteResolution:
			if !gitCommitID.MatchString(result.ResolvedCommit) || !validProtocolDigest(result.ResolvedContentDigest) {
				return fmt.Errorf("%w: successful Git resolution lacks a commit and a content digest", ErrMalformedFrame)
			}
			if result.ResolvedReference != "" || result.ResolvedMediaType != "" || result.ResolvedDigest != "" || result.ResolvedSize != 0 {
				return fmt.Errorf("%w: Git resolution carries OCI descriptor metadata", ErrMalformedFrame)
			}
		default:
			if result.ResolvedReference == "" || result.ResolvedMediaType == "" || result.ResolvedDigest == "" || result.ResolvedSize < 0 {
				return fmt.Errorf("%w: successful resolution lacks typed descriptor evidence", ErrMalformedFrame)
			}
			if err := ocireference.ValidatePinned(result.ResolvedReference, result.ResolvedDigest); err != nil {
				return fmt.Errorf("%w: invalid resolved reference", ErrMalformedFrame)
			}
		}
	} else if result.ResolvedReference != "" || result.ResolvedMediaType != "" || result.ResolvedSize != 0 || remoteResolution {
		return fmt.Errorf("%w: resolved source metadata on a non-resolve operation", ErrMalformedFrame)
	}
	if result.ResolvedDigest != "" && result.Operation != OperationResolve && result.Operation != OperationVerify {
		return fmt.Errorf("%w: resolved digest on an unrelated operation", ErrMalformedFrame)
	}
	if result.MigrationHistory != nil && result.Operation != OperationMigrationHistory {
		return fmt.Errorf("%w: migration history on an unrelated operation", ErrMalformedFrame)
	}
	if result.MigrationRun != nil && result.Operation != OperationMigrationApply {
		return fmt.Errorf("%w: migration run report on an unrelated operation", ErrMalformedFrame)
	}
	if result.ShadowIdentityDigest != "" && result.Operation != OperationMigrationHistory && result.Operation != OperationMigrationApply {
		return fmt.Errorf("%w: shadow identity on an operation that reads no shadow database", ErrMalformedFrame)
	}
	if advice := result.DriftAdvice; advice != nil {
		if result.Operation != OperationMigrationHistory || result.Error != nil || result.MigrationHistory == nil ||
			result.ShadowIdentityDigest == "" {
			return fmt.Errorf("%w: drift advice outside a history read that holds a shadow database", ErrMalformedFrame)
		}
		if err := advice.Validate(); err != nil {
			return fmt.Errorf("%w: %v", ErrMalformedFrame, err)
		}
	}
	if report := result.MigrationRun; report != nil {
		if report.DriftCheck != nil {
			return fmt.Errorf("%w: migration run report carries Ptah's drift check text", ErrMalformedFrame)
		}
		if summary := report.DriftSummary; summary != nil {
			if result.ShadowIdentityDigest == "" {
				return fmt.Errorf("%w: drift check from an Apply that holds no shadow database", ErrMalformedFrame)
			}
			if err := summary.Validate(); err != nil {
				return fmt.Errorf("%w: %v", ErrMalformedFrame, err)
			}
			if summary.Refused() && (report.Outcome != dataplane.MigrationOutcomeFailed || len(report.Applied) != 0 ||
				len(report.AppliedRepeatables) != 0 || report.Failure != nil) {
				return fmt.Errorf("%w: a refusing drift check beside a run that ran migrations", ErrMalformedFrame)
			}
		}
		// The selection decides whether the run did what the plan approved,
		// and the applied identities reach status, so both are held to what
		// the runner's decoder holds them to.
		if err := report.ValidateRepeatables(); err != nil {
			return fmt.Errorf("%w: %v", ErrMalformedFrame, err)
		}
	}
	if report := result.MigrationRun; report != nil && report.MigrationLog != nil {
		if err := report.MigrationLog.Validate(report.Planned, report.PlannedRepeatableIdentities()); err != nil {
			return fmt.Errorf("%w: %v", ErrMalformedFrame, err)
		}
		for _, loss := range report.MigrationLog.Lost {
			if loss.Message != "" {
				return fmt.Errorf("%w: a lost migration log entry carries its message", ErrMalformedFrame)
			}
		}
	}
	if failure := result.ApplyFailure; failure != nil {
		if result.Operation != OperationApply || result.Error == nil || !reportsApplyFailure(result.Error.Code) {
			return fmt.Errorf("%w: apply failure on a result that is not an Apply's reported failure", ErrMalformedFrame)
		}
		if err := failure.Validate(); err != nil {
			return fmt.Errorf("%w: %v", ErrMalformedFrame, err)
		}
	}
	if result.Error == nil && result.Operation == OperationMigrationHistory && result.MigrationHistory == nil {
		return fmt.Errorf("%w: successful migration history lacks its report", ErrMalformedFrame)
	}
	if result.Error == nil && result.Operation == OperationMigrationApply && result.MigrationRun == nil {
		return fmt.Errorf("%w: successful migration run lacks its report", ErrMalformedFrame)
	}
	if result.ObservedArtifactType != "" && result.Operation != OperationVerify {
		return fmt.Errorf("%w: artifact type on a non-verify operation", ErrMalformedFrame)
	}
	if len(result.VerificationRequirements) > 0 {
		if result.Operation != OperationVerify || result.Error == nil || result.Error.Code != "verification_refused" ||
			len(result.VerificationRequirements) > 64 {
			return fmt.Errorf("%w: verification requirements lack a refusal binding", ErrMalformedFrame)
		}
		previous := ""
		for _, requirement := range result.VerificationRequirements {
			if !runnerRequirementPattern.MatchString(requirement) || previous != "" && strings.Compare(previous, requirement) >= 0 {
				return fmt.Errorf("%w: invalid verification requirement set", ErrMalformedFrame)
			}
			previous = requirement
		}
	}
	if result.Operation == OperationVerify && result.Error != nil && result.Error.Code == "verification_refused" &&
		len(result.VerificationRequirements) == 0 {
		return fmt.Errorf("%w: verification refusal lacks typed requirements", ErrMalformedFrame)
	}
	if result.Operation == OperationVerify && result.Error != nil && result.Error.Code == "verification_refused" {
		localDigestPinRefusal := result.ChildExitCode == 0 &&
			len(result.VerificationRequirements) == 1 && result.VerificationRequirements[0] == "require_digest_pin"
		if result.ChildExitCode != 2 && !localDigestPinRefusal {
			return fmt.Errorf("%w: verification refusal has an invalid child exit binding", ErrMalformedFrame)
		}
	}
	if result.Operation == OperationVerify && result.Error == nil &&
		(result.ResolvedDigest == "" || result.ObservedArtifactType == "") {
		return fmt.Errorf("%w: successful verification lacks typed artifact evidence", ErrMalformedFrame)
	}
	if result.Operation == OperationPlan && result.Error == nil {
		if !result.PlanOutcome.Valid() {
			return fmt.Errorf("%w: successful plan result lacks an explicit outcome", ErrMalformedFrame)
		}
		switch result.PlanOutcome {
		case PlanOutcomeChanges:
			if result.Stdout == "" || result.PlanContentDigest == "" {
				return fmt.Errorf("%w: changed plan outcome lacks immutable content", ErrMalformedFrame)
			}
		case PlanOutcomeNoChanges:
			if result.Stdout != "" || result.PlanContentDigest != "" {
				return fmt.Errorf("%w: no-change plan outcome carries executable content", ErrMalformedFrame)
			}
		case PlanOutcomeUndecided:
			if result.Stdout != "" || result.PlanContentDigest != "" {
				return fmt.Errorf("%w: undecided plan outcome carries executable content", ErrMalformedFrame)
			}
			if strings.TrimSpace(result.Undecided) == "" || len(result.Undecided) > MaxUndecidedBytes ||
				!utf8.ValidString(result.Undecided) {
				return fmt.Errorf("%w: undecided plan outcome does not name what was undecided", ErrMalformedFrame)
			}
		}
	} else if result.PlanOutcome != "" {
		return fmt.Errorf("%w: plan outcome is set on a non-successful plan result", ErrMalformedFrame)
	}
	if result.Undecided != "" && result.PlanOutcome != PlanOutcomeUndecided {
		return fmt.Errorf("%w: undecided objects are named outside an undecided plan outcome", ErrMalformedFrame)
	}
	if (len(result.UnmatchedExclude) != 0 || result.UnmatchedExcludeOmitted != 0) && result.PlanOutcome == "" {
		return fmt.Errorf("%w: unmatched exclude selectors are named outside a successful plan", ErrMalformedFrame)
	}
	if err := dataplane.ValidateUnmatchedExclude(result.UnmatchedExclude, result.UnmatchedExcludeOmitted); err != nil {
		return fmt.Errorf("%w: %w", ErrMalformedFrame, err)
	}
	if result.Operation == OperationObserve && result.Error == nil {
		if result.Stdout != "" || result.DriftReportDigest == "" || result.TargetIdentityDigest == "" ||
			!validObservedDialect(result.ObservedDialect) || result.DriftFindingCount < 0 {
			return fmt.Errorf("%w: successful observation lacks a credential-free summary", ErrMalformedFrame)
		}
		if result.ObservedDrift {
			if !validDriftSeverity(result.HighestDriftSeverity) {
				return fmt.Errorf("%w: drift observation has invalid severity", ErrMalformedFrame)
			}
			if err := validateDriftFindingSummaries(result); err != nil {
				return err
			}
		} else if result.HighestDriftSeverity != "" {
			return fmt.Errorf("%w: converged observation carries a drift severity", ErrMalformedFrame)
		} else if err := validateUndecidedFindingSummaries(result); err != nil {
			return err
		}
		if err := validateDriftInventory(result.DriftInventory); err != nil {
			return err
		}
	} else if result.ObservedDialect != "" || result.ObservedDrift || result.HighestDriftSeverity != "" ||
		result.DriftFindingCount != 0 || len(result.DriftFindings) != 0 || len(result.DriftInventory) != 0 {
		return fmt.Errorf("%w: observation summary is set on a non-successful observation", ErrMalformedFrame)
	}
	if options.ExpectedOperation != "" && result.Operation != options.ExpectedOperation {
		return fmt.Errorf("%w: operation binding mismatch", ErrMalformedFrame)
	}
	if options.ExpectedOperationID != "" && result.OperationID != options.ExpectedOperationID {
		return fmt.Errorf("%w: operation ID binding mismatch", ErrMalformedFrame)
	}
	return nil
}

// validateDriftInventory holds an observation's inventory to the vocabulary
// and to the order the runner writes it in, so two frames of one report are
// the same bytes.
func validateDriftInventory(inventory []DriftInventorySummary) error {
	if len(inventory) > dataplane.MaxDriftInventoryEntries {
		return fmt.Errorf("%w: drift observation counts too many kinds", ErrMalformedFrame)
	}
	for index, entry := range inventory {
		if !dataplane.IsKnownDriftInventoryKind(entry.Kind) || entry.Desired < 0 || entry.Observed < 0 {
			return fmt.Errorf("%w: drift observation has an invalid inventory entry", ErrMalformedFrame)
		}
		if index > 0 && strings.Compare(inventory[index-1].Kind, entry.Kind) >= 0 {
			return fmt.Errorf("%w: drift inventory is not in kind order", ErrMalformedFrame)
		}
	}
	return nil
}

// validateDriftFindingSummaries holds a drift observation's findings to its
// count and its highest severity.
//
// Drift with no findings is a report that found differences in no category it
// counts, such as a grant. It carries a zero count and the severity an empty
// list rates, which is safe; a count or a severity above that would describe
// findings the frame does not hold.
func validateDriftFindingSummaries(result Result) error {
	if len(result.DriftFindings) == 0 {
		switch {
		case result.DriftFindingCount != 0:
			return fmt.Errorf("%w: drift finding summaries do not match the total count", ErrMalformedFrame)
		case result.HighestDriftSeverity != "safe":
			return fmt.Errorf("%w: drift finding summaries do not match the highest severity", ErrMalformedFrame)
		}
		return nil
	}
	if len(result.DriftFindings) > maxDriftFindings {
		return fmt.Errorf("%w: drift observation has an invalid finding summary count", ErrMalformedFrame)
	}
	var carried int64
	previousRank := int(^uint(0) >> 1)
	previousCategory := ""
	seen := make(map[string]struct{}, len(result.DriftFindings))
	for index, finding := range result.DriftFindings {
		if !dataplane.IsKnownDriftFindingCategory(finding.Category) || finding.Count <= 0 ||
			!validDriftSeverity(finding.Severity) {
			return fmt.Errorf("%w: drift observation has an invalid finding summary", ErrMalformedFrame)
		}
		if _, duplicate := seen[finding.Category]; duplicate {
			return fmt.Errorf("%w: drift observation has duplicate finding summaries", ErrMalformedFrame)
		}
		seen[finding.Category] = struct{}{}
		rank := driftSeverityRank(finding.Severity)
		if index > 0 && (rank > previousRank || rank == previousRank && strings.Compare(previousCategory, finding.Category) >= 0) {
			return fmt.Errorf("%w: drift finding summaries are not in canonical order", ErrMalformedFrame)
		}
		if index == 0 && finding.Severity != result.HighestDriftSeverity {
			return fmt.Errorf("%w: drift finding summaries do not match the highest severity", ErrMalformedFrame)
		}
		carried += int64(finding.Count)
		if carried > int64(^uint32(0)>>1) {
			return fmt.Errorf("%w: drift finding summary count exceeds the supported range", ErrMalformedFrame)
		}
		previousRank = rank
		previousCategory = finding.Category
	}
	if carried != int64(result.DriftFindingCount) {
		return fmt.Errorf("%w: drift finding summaries do not match the total count", ErrMalformedFrame)
	}
	return nil
}

// validateUndecidedFindingSummaries holds an observation that found no drift
// to no findings, or to the one finding of declared objects Ptah could not
// decide: a read that did not look is not one that matched, and the frame says
// which. The severity Ptah rates that finding is not drift's, so the frame
// carries no highest severity for it.
func validateUndecidedFindingSummaries(result Result) error {
	switch {
	case len(result.DriftFindings) == 0 && result.DriftFindingCount == 0:
		return nil
	case len(result.DriftFindings) != 1 || result.DriftFindings[0].Category != dataplane.DriftFindingUndecided:
		return fmt.Errorf("%w: converged observation carries drift findings", ErrMalformedFrame)
	case result.DriftFindings[0].Count <= 0 || !validDriftSeverity(result.DriftFindings[0].Severity):
		return fmt.Errorf("%w: drift observation has an invalid finding summary", ErrMalformedFrame)
	case result.DriftFindings[0].Count != result.DriftFindingCount:
		return fmt.Errorf("%w: drift finding summaries do not match the total count", ErrMalformedFrame)
	}
	return nil
}

func validObservedDialect(value string) bool {
	switch value {
	case "postgres", "postgresql", "mysql", "mariadb":
		return true
	default:
		return false
	}
}

func validDriftSeverity(value string) bool {
	switch value {
	case "safe", "info", "warning", "error", "destructive":
		return true
	default:
		return false
	}
}

func driftSeverityRank(value string) int {
	switch value {
	case "safe":
		return 1
	case "info":
		return 2
	case "warning":
		return 3
	case "error":
		return 4
	case "destructive":
		return 5
	default:
		return 0
	}
}

func hasControlCharacter(value string) bool {
	for _, character := range value {
		if character < 0x20 || character == 0x7f {
			return true
		}
	}
	return false
}

// maxResolvedVersionIDBytes bounds an S3 object version, as the API does.
const maxResolvedVersionIDBytes = 1024

// resolvedVersionID is printable ASCII without a space, as the API holds an
// S3 version ID.
var resolvedVersionID = regexp.MustCompile(`^[!-~]+$`)

func validProtocolDigest(value string) bool {
	if len(value) != len("sha256:")+sha256.Size*2 || value[:len("sha256:")] != "sha256:" {
		return false
	}
	for _, character := range value[len("sha256:"):] {
		if (character < '0' || character > '9') && (character < 'a' || character > 'f') {
			return false
		}
	}
	return true
}
