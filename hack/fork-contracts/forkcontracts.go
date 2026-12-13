// Package forkcontracts holds the versioned wire-contract fixtures for the
// fork's own HTTP surfaces. Each fixture pins routes, status codes, JSON field
// names and types, and the sensitive fields that must never appear, for one
// surface. The fixtures are embedded so any package can load them, and a
// checked-in baseline digest makes a silent rewrite of the v1 baseline fail a
// test rather than pass unnoticed.
//
// Transitioning a contract is deliberate: add a new versioned directory and
// baseline, keep the old one for the previous-release window, and change
// CurrentVersion in the same reviewed commit. See docs/fork-contracts.md.
package forkcontracts

import (
	"bytes"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"sort"
	"strconv"
	"strings"
)

// CurrentVersion selects this test process's fixture set. CI starts a new
// process per supported version; ordinary go test uses the newest version.
var CurrentVersion = selectedVersion()

func selectedVersion() int {
	raw, err := fixtureFS.ReadFile("versions.json")
	if err != nil {
		panic(err)
	}
	var manifest struct {
		Current   int
		Supported []int
	}
	if err = json.Unmarshal(raw, &manifest); err != nil {
		panic(err)
	}
	requested := os.Getenv("FORK_CONTRACT_VERSION")
	if requested == "" {
		return manifest.Current
	}
	for _, version := range manifest.Supported {
		if strconv.Itoa(version) == requested {
			return version
		}
	}
	panic("unsupported fork fixture version")
}

//go:embed v*/*.json baseline/*.json extensions/*.json versions.json
var fixtureFS embed.FS

// surfaces is the fixed inventory of fork wire contracts. It is stable so a
// missing fixture fails loudly instead of silently shrinking the check.
var surfaces = []string{
	"broker-admin",
	"parameter-options",
	"run-action-policy",
	"run-view-summary",
	"runner-fleet",
	"runner-plugin",
	"runner-worker",
}

// Document is one surface's versioned fixture set.
type Document struct {
	Surface string `json:"surface"`
	Version int    `json:"version"`
	Summary string `json:"summary"`
	// ExcludedSensitive lists literal substrings that must not appear in any
	// response body of this surface.
	ExcludedSensitive []string `json:"excludedSensitive,omitempty"`
	// Cases pin request routes, methods, statuses, headers and bodies.
	Cases []Case `json:"cases,omitempty"`
	// Requests and Responses pin wire encodings independently of a route.
	Requests  []Wire `json:"requests,omitempty"`
	Responses []Wire `json:"responses,omitempty"`
	// Canonical pins exact signed strings for protocol canonicalization.
	Canonical []Canonical `json:"canonical,omitempty"`
	// Rejections pin errors a protocol must return for invalid input.
	Rejections []Rejection `json:"rejections,omitempty"`
}

// Case is one request/response expectation. Setup and Auth name the fixture
// scenario a package test must construct; they are not wire values.
type Case struct {
	Name    string            `json:"name"`
	Setup   string            `json:"setup,omitempty"`
	Auth    string            `json:"auth,omitempty"`
	Method  string            `json:"method,omitempty"`
	Body    string            `json:"body,omitempty"`
	Target  string            `json:"target"`
	Status  int               `json:"status"`
	Headers map[string]string `json:"headers,omitempty"`
	// AbsentHeaders must be empty on the response.
	AbsentHeaders []string `json:"absentHeaders,omitempty"`
	// Response is the exact JSON body, compared after canonicalization.
	Response string `json:"response,omitempty"`
	// Contains is a literal substring the body must contain, for responses
	// whose full shape includes many generated fields.
	Contains string `json:"contains,omitempty"`
	// Fields pins JSON field paths and their types on the body.
	Fields []Field `json:"fields,omitempty"`
}

// Wire is one exact JSON encoding.
type Wire struct {
	Name string `json:"name"`
	JSON string `json:"json"`
	// Fields pins the encoding's field paths and types.
	Fields []Field `json:"fields,omitempty"`
	// ExcludedSensitive lists literal substrings that must not appear.
	ExcludedSensitive []string `json:"excludedSensitive,omitempty"`
}

// Field pins one JSON field path and type. A path such as "items[].label"
// iterates an array; a trailing "[]" with no further tokens pins the element
// type.
type Field struct {
	Path string `json:"path"`
	Type string `json:"type"`
}

// Canonical pins one exact signed canonical string.
type Canonical struct {
	Name    string `json:"name"`
	Message string `json:"message"`
}

// Rejection pins one expected invalid-input error.
type Rejection struct {
	Name  string `json:"name"`
	Error string `json:"error"`
}

type baseline struct {
	Version  int               `json:"version"`
	Fixtures map[string]string `json:"fixtures"`
}

// Surfaces returns the fixed surface inventory.
func Surfaces() []string {
	return append([]string(nil), surfaces...)
}

// Load reads and validates one surface's current-version fixture.
func Load(surface string) (*Document, error) {
	if !knownSurface(surface) {
		return nil, fmt.Errorf("unknown fork contract surface %q", surface)
	}
	raw, err := Raw(surface)
	if err != nil {
		return nil, err
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	var doc Document
	if err := dec.Decode(&doc); err != nil {
		return nil, fmt.Errorf("decoding %s fork contract: %w", surface, err)
	}
	if err := dec.Decode(new(any)); !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("%s fork contract has trailing data", surface)
	}
	return &doc, nil
}

// Raw returns the embedded fixture bytes. It is exported so a test can prove
// the baseline digest detects an edit.
func Raw(surface string) ([]byte, error) {
	if !knownSurface(surface) {
		return nil, fmt.Errorf("unknown fork contract surface %q", surface)
	}
	raw, err := fixtureFS.ReadFile(fmt.Sprintf("v%d/%s.json", CurrentVersion, surface))
	if err != nil {
		return nil, fmt.Errorf("reading %s fork contract: %w", surface, err)
	}
	return raw, nil
}

// Digest is the baseline digest of fixture bytes.
func Digest(raw []byte) string {
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

// Baseline returns the checked-in digest for one surface.
func Baseline(surface string) (string, error) {
	doc, err := loadBaseline()
	if err != nil {
		return "", err
	}
	digest, ok := doc.Fixtures[surface]
	if !ok {
		return "", fmt.Errorf("baseline lists no fixture for %q", surface)
	}
	return digest, nil
}

func loadBaseline() (baseline, error) {
	raw, err := fixtureFS.ReadFile(fmt.Sprintf("baseline/v%d.json", CurrentVersion))
	if err != nil {
		return baseline{}, fmt.Errorf("reading fork contract baseline: %w", err)
	}
	var doc baseline
	if err := json.Unmarshal(raw, &doc); err != nil {
		return baseline{}, fmt.Errorf("decoding fork contract baseline: %w", err)
	}
	return doc, nil
}

// VerifyFixtures checks that every expected surface has a fixture at the
// current version and that its bytes still match the checked-in baseline.
func VerifyFixtures() error {
	doc, err := loadBaseline()
	if err != nil {
		return err
	}
	var errs []error
	if doc.Version != CurrentVersion {
		errs = append(errs, fmt.Errorf("baseline version is %d, want %d", doc.Version, CurrentVersion))
	}
	seen := map[string]bool{}
	for _, surface := range surfaces {
		seen[surface] = true
		raw, err := Raw(surface)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		fixture, err := Load(surface)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		if fixture.Surface != surface {
			errs = append(errs, fmt.Errorf("%s fixture names surface %q", surface, fixture.Surface))
		}
		if fixture.Version != CurrentVersion {
			errs = append(errs, fmt.Errorf("%s fixture version is %d, want %d", surface, fixture.Version, CurrentVersion))
		}
		if len(fixture.Cases)+len(fixture.Requests)+len(fixture.Responses)+len(fixture.Canonical)+len(fixture.Rejections) == 0 {
			errs = append(errs, fmt.Errorf("%s fixture pins nothing", surface))
		}
		want, ok := doc.Fixtures[surface]
		if !ok {
			errs = append(errs, fmt.Errorf("baseline lists no fixture for %q", surface))
			continue
		}
		if got := Digest(raw); got != want {
			errs = append(errs, fmt.Errorf("%s fixture was rewritten: digest %s, baseline %s", surface, got, want))
		}
	}
	var extra []string
	for surface := range doc.Fixtures {
		if !seen[surface] {
			extra = append(extra, surface)
		}
	}
	sort.Strings(extra)
	for _, surface := range extra {
		errs = append(errs, fmt.Errorf("baseline lists unknown fixture %q", surface))
	}
	return errors.Join(errs...)
}

func knownSurface(surface string) bool {
	for _, known := range surfaces {
		if surface == known {
			return true
		}
	}
	return false
}

// Case returns the named case, or an error naming the missing case.
func (d *Document) Case(name string) (*Case, error) {
	for i := range d.Cases {
		if d.Cases[i].Name == name {
			return &d.Cases[i], nil
		}
	}
	return nil, fmt.Errorf("%s fixture has no case %q", d.Surface, name)
}

// Wire returns the named wire encoding from a list.
func WireNamed(list []Wire, name string) (*Wire, error) {
	for i := range list {
		if list[i].Name == name {
			return &list[i], nil
		}
	}
	return nil, fmt.Errorf("fixture has no wire %q", name)
}

// CanonicalNamed returns the named canonical string.
func CanonicalNamed(list []Canonical, name string) (*Canonical, error) {
	for i := range list {
		if list[i].Name == name {
			return &list[i], nil
		}
	}
	return nil, fmt.Errorf("fixture has no canonical %q", name)
}

// RejectionNamed returns the named rejection.
func RejectionNamed(list []Rejection, name string) (*Rejection, error) {
	for i := range list {
		if list[i].Name == name {
			return &list[i], nil
		}
	}
	return nil, fmt.Errorf("fixture has no rejection %q", name)
}

// Observation is one real response a test collected from the implementation.
type Observation struct {
	Status int
	Header http.Header
	Body   []byte
}

// Check compares an observation with a pinned case.
func (c *Case) Check(obs Observation) error {
	var errs []error
	if c.Status != 0 && obs.Status != c.Status {
		errs = append(errs, fmt.Errorf("status is %d, want %d", obs.Status, c.Status))
	}
	for key, want := range c.Headers {
		if got := obs.Header.Get(key); got != want {
			errs = append(errs, fmt.Errorf("header %s is %q, want %q", key, got, want))
		}
	}
	for _, key := range c.AbsentHeaders {
		if got := obs.Header.Get(key); got != "" {
			errs = append(errs, fmt.Errorf("header %s is %q, want it absent", key, got))
		}
	}
	if c.Response != "" {
		if err := CheckWire([]byte(c.Response), obs.Body); err != nil {
			errs = append(errs, err)
		}
	}
	if c.Contains != "" && !bytes.Contains(obs.Body, []byte(c.Contains)) {
		errs = append(errs, fmt.Errorf("body does not contain %q: %s", c.Contains, obs.Body))
	}
	if len(c.Fields) > 0 {
		if err := CheckFields(obs.Body, c.Fields); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// CheckWire compares two JSON encodings after canonicalization, so key order
// and insignificant whitespace do not matter but a renamed field, a changed
// type, or a rewritten value does.
func CheckWire(expected, actual []byte) error {
	want, err := CanonicalJSON(expected)
	if err != nil {
		return fmt.Errorf("fixture JSON is invalid: %w", err)
	}
	got, err := CanonicalJSON(actual)
	if err != nil {
		return fmt.Errorf("actual JSON is invalid: %w", err)
	}
	if !bytes.Equal(want, got) {
		return fmt.Errorf("wire contract drift:\nwant %s\ngot  %s", want, got)
	}
	return nil
}

// CanonicalJSON re-encodes JSON with object keys sorted and numbers preserved.
func CanonicalJSON(raw []byte) ([]byte, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var value any
	if err := dec.Decode(&value); err != nil {
		return nil, err
	}
	if err := dec.Decode(new(any)); !errors.Is(err, io.EOF) {
		return nil, errors.New("trailing JSON value")
	}
	return json.Marshal(value)
}

// CheckFields asserts every pinned path exists with the pinned type.
func CheckFields(raw []byte, fields []Field) error {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var value any
	if err := dec.Decode(&value); err != nil {
		return fmt.Errorf("body is not JSON: %w", err)
	}
	var errs []error
	for _, field := range fields {
		got, err := fieldType(value, strings.Split(field.Path, "."))
		if err != nil {
			errs = append(errs, fmt.Errorf("field %s: %w", field.Path, err))
			continue
		}
		if got != field.Type {
			errs = append(errs, fmt.Errorf("field %s is %s, want %s", field.Path, got, field.Type))
		}
	}
	return errors.Join(errs...)
}

func fieldType(value any, tokens []string) (string, error) {
	if len(tokens) == 0 {
		return typeName(value), nil
	}
	object, ok := value.(map[string]any)
	if !ok {
		return "", fmt.Errorf("parent is %s, not an object", typeName(value))
	}
	name, wildcard := strings.CutSuffix(tokens[0], "[]")
	child, ok := object[name]
	if !ok {
		return "", errors.New("missing")
	}
	if !wildcard {
		return fieldType(child, tokens[1:])
	}
	array, ok := child.([]any)
	if !ok {
		return "", fmt.Errorf("%s is %s, not an array", name, typeName(child))
	}
	if len(array) == 0 {
		return "", fmt.Errorf("%s is empty", name)
	}
	if len(tokens) == 1 {
		kind := typeName(array[0])
		for i, element := range array[1:] {
			if typeName(element) != kind {
				return "", fmt.Errorf("%s[%d] is %s, want %s", name, i+1, typeName(element), kind)
			}
		}
		return kind, nil
	}
	for i, element := range array {
		if _, err := fieldType(element, tokens[1:]); err != nil {
			return "", fmt.Errorf("%s[%d]: %w", name, i, err)
		}
	}
	return fieldType(array[0], tokens[1:])
}

func typeName(value any) string {
	switch v := value.(type) {
	case nil:
		return "null"
	case bool:
		return "boolean"
	case string:
		return "string"
	case json.Number:
		if strings.ContainsAny(v.String(), ".eE") {
			return "number"
		}
		return "integer"
	case []any:
		return "array"
	case map[string]any:
		return "object"
	default:
		return fmt.Sprintf("%T", value)
	}
}

// CheckExcluded asserts none of the sensitive values or field names appear.
func CheckExcluded(raw []byte, excluded []string) error {
	var errs []error
	for _, sensitive := range excluded {
		if sensitive == "" {
			continue
		}
		if bytes.Contains(raw, []byte(sensitive)) {
			errs = append(errs, fmt.Errorf("body contains sensitive value or field %q", sensitive))
		}
	}
	return errors.Join(errs...)
}
