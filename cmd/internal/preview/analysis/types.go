package analysis

import (
	"slices"

	pb "github.com/k-kohey/axe/internal/preview/analysisproto"
)

// Member is a computed property, method or subscript of a type, or a function or computed variable
// at the top level of a file. It has what a thunk needs to declare a replacement that matches.
type Member struct {
	// Position is the position among the file's parsed members. It identifies the member across
	// edits as long as the file's skeleton stays the same.
	Position int
	// Line is the line of the member's var/func/subscript keyword (0 = unknown).
	Line   int
	Kind   pb.MemberSourceKind
	Static bool   // static or class
	Name   string // "greet"
	// Selector names the member in @_dynamicReplacement: "greet(name:)", or the name of a property.
	Selector string
	// Modifiers are the attributes and modifiers to repeat, e.g. "@available(iOS 18, *) mutating".
	Modifiers string
	// Signature is what the replacement has after the name: "(name: String) -> String", or
	// ": some View" for a property.
	Signature string
	Bodies    []Body
	// Context describes the extension the replacement has to be declared in.
	Context ExtensionContext
}

// Body is the code between the braces of a member or of one of its accessors.
type Body struct {
	Accessor string // what precedes the brace of an accessor, e.g. "set"; empty for that of the member
	Line     int
	EndLine  int // of the closing brace
	Source   string
}

// ExtensionContext is what an extension has to repeat from the declarations enclosing a member.
type ExtensionContext struct {
	Attributes   string // e.g. "@available(iOS 18, *)"
	Requirements string // generic requirements without "where", e.g. "Content == Text"
}

// TypeInfo describes a Swift type parsed from a source file. One without a name holds the members
// at the top level of the file.
type TypeInfo struct {
	Name           string
	Kind           string
	AccessLevel    string
	InheritedTypes []string
	Members        []Member
}

// IsView returns true if this type conforms to SwiftUI.View.
func (t TypeInfo) IsView() bool {
	for _, inherited := range t.InheritedTypes {
		if inherited == "View" || inherited == "SwiftUI.View" {
			return true
		}
	}
	return false
}

// FullName returns the name of a member of t for messages, such as "HogeView.greet(name:)".
func (t TypeInfo) FullName(m Member) string {
	if t.Name == "" {
		return m.Selector
	}
	return t.Name + "." + m.Selector
}

// FileThunkData holds one file's worth of data for per-file thunk generation.
type FileThunkData struct {
	FileName   string     // e.g. "ChildView.swift"
	AbsPath    string     // absolute path to the source file
	Types      []TypeInfo // types with the members that the thunk replaces
	Imports    []string   // non-SwiftUI imports
	ModuleName string     // Swift module this file belongs to (e.g. "DSComponents"); empty = main module

	// Ambiguous holds the members of which only some are in the last build, when it is not clear
	// which ones. The file has to be rebuilt to tell, or used without them (see Restrict).
	Ambiguous []TypeInfo

	// foreignFlags is true when the thunk is not compiled with the flags of the file's module.
	foreignFlags bool
}

// Positions returns the Member.Position of every member in Types.
func (f FileThunkData) Positions() map[int]bool {
	positions := make(map[int]bool)
	for _, t := range f.Types {
		for _, m := range t.Members {
			positions[m.Position] = true
		}
	}
	return positions
}

// Restrict returns the file with only the members at the given positions (see Member.Position).
// Types without any remaining member are dropped.
func (f FileThunkData) Restrict(positions map[int]bool) FileThunkData {
	f.Types = filterMembers(f.Types, func(_ TypeInfo, m Member) bool { return positions[m.Position] })
	f.Ambiguous = nil
	return f
}

// RestrictToNamesIn returns the file with only the members that old replaces. Unlike Restrict,
// it can compare versions of a file between which members have changed position.
func (f FileThunkData) RestrictToNamesIn(old FileThunkData) FileThunkData {
	type fullName struct {
		name   string
		static bool
	}
	names := make(map[fullName]bool)
	for _, t := range old.Types {
		for _, m := range t.Members {
			names[fullName{t.FullName(m), m.Static}] = true
		}
	}
	inOld := func(t TypeInfo, m Member) bool { return names[fullName{t.FullName(m), m.Static}] }
	f.Types = filterMembers(f.Types, inOld)
	f.Ambiguous = filterMembers(f.Ambiguous, inOld)
	return f
}

func filterMembers(types []TypeInfo, keep func(TypeInfo, Member) bool) []TypeInfo {
	var kept []TypeInfo
	for _, t := range types {
		t.Members = slices.DeleteFunc(slices.Clone(t.Members), func(m Member) bool { return !keep(t, m) })
		if len(t.Members) > 0 {
			kept = append(kept, t)
		}
	}
	return kept
}

// PreviewBlock describes a #Preview { ... } block in the source.
type PreviewBlock struct {
	StartLine int
	Title     string // e.g. "Dark Mode", empty for unnamed
	Source    string // the whole macro as written, with its attributes and arguments
}
