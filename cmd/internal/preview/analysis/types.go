package analysis

import (
	"iter"
	"slices"
)

// PropertyInfo describes a computed property inside a Swift type.
type PropertyInfo struct {
	Name     string // "body", "backgroundColor", etc.
	TypeExpr string // "some View", "Color", etc.
	BodyLine int
	Source   string
	Replacement
}

// MethodInfo describes a method (func) inside a Swift type.
type MethodInfo struct {
	Name      string // "greet"
	Selector  string // "greet(name:)" — @_dynamicReplacement 用セレクタ
	Signature string // "(name: String) -> String" — ( から { の直前まで
	BodyLine  int
	Source    string
	Replacement
}

// Replacement is what a thunk needs besides the body to declare a replacement that matches
// the original member.
type Replacement struct {
	// Member is the position of the member among the file's parsed members. It identifies the
	// member across edits as long as the file's skeleton stays the same.
	Member int
	// Line is the line of the member's var/func keyword (0 = unknown).
	Line int
	// Modifiers are the attributes and modifiers to repeat, e.g. "@available(iOS 18, *) mutating".
	Modifiers string
	// Context describes the extension the replacement has to be declared in.
	Context ExtensionContext
}

// ExtensionContext is what an extension has to repeat from the declarations enclosing a member.
type ExtensionContext struct {
	Attributes   string // e.g. "@available(iOS 18, *)"
	Requirements string // generic requirements without "where", e.g. "Content == Text"
}

// TypeInfo describes a Swift type parsed from a source file.
type TypeInfo struct {
	Name           string
	Kind           string
	AccessLevel    string
	InheritedTypes []string
	Properties     []PropertyInfo
	Methods        []MethodInfo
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

// Members returns every member by its name, which is the selector for methods.
func (t TypeInfo) Members() iter.Seq2[string, Replacement] {
	return func(yield func(string, Replacement) bool) {
		for _, p := range t.Properties {
			if !yield(p.Name, p.Replacement) {
				return
			}
		}
		for _, m := range t.Methods {
			if !yield(m.Selector, m.Replacement) {
				return
			}
		}
	}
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

// Members returns the Replacement.Member of every member in Types.
func (f FileThunkData) Members() map[int]bool {
	members := make(map[int]bool)
	for _, t := range f.Types {
		for _, r := range t.Members() {
			members[r.Member] = true
		}
	}
	return members
}

// Restrict returns the file with only the given members (Replacement.Member values).
// Types without any remaining member are dropped.
func (f FileThunkData) Restrict(members map[int]bool) FileThunkData {
	f.Types = filterMembers(f.Types, func(_, _ string, r Replacement) bool { return members[r.Member] })
	f.Ambiguous = nil
	return f
}

// RestrictToNamesIn returns the file with only the members that old replaces. Unlike Restrict,
// it can compare versions of a file between which members have changed position.
func (f FileThunkData) RestrictToNamesIn(old FileThunkData) FileThunkData {
	type fullName struct{ typeName, member string }
	names := make(map[fullName]bool)
	for _, t := range old.Types {
		for name := range t.Members() {
			names[fullName{t.Name, name}] = true
		}
	}
	inOld := func(typeName, name string, _ Replacement) bool { return names[fullName{typeName, name}] }
	f.Types = filterMembers(f.Types, inOld)
	f.Ambiguous = filterMembers(f.Ambiguous, inOld)
	return f
}

func filterMembers(types []TypeInfo, keep func(typeName, name string, r Replacement) bool) []TypeInfo {
	var kept []TypeInfo
	for _, t := range types {
		t.Properties = slices.DeleteFunc(slices.Clone(t.Properties), func(p PropertyInfo) bool {
			return !keep(t.Name, p.Name, p.Replacement)
		})
		t.Methods = slices.DeleteFunc(slices.Clone(t.Methods), func(m MethodInfo) bool {
			return !keep(t.Name, m.Selector, m.Replacement)
		})
		if len(t.Properties) > 0 || len(t.Methods) > 0 {
			kept = append(kept, t)
		}
	}
	return kept
}

// PreviewBlock describes a #Preview { ... } block in the source.
type PreviewBlock struct {
	StartLine int
	Title     string // e.g. "Dark Mode", empty for unnamed
	Source    string
}

// PreviewableProperty holds a single @Previewable declaration
// extracted from a #Preview block, with the @Previewable prefix removed.
type PreviewableProperty struct {
	Source string // e.g. "@State var modelData = ModelData()"
}

// TransformedPreview holds the result of transforming a #Preview block:
// @Previewable lines become wrapper struct properties, the rest becomes body source.
type TransformedPreview struct {
	Properties []PreviewableProperty
	BodySource string
}
