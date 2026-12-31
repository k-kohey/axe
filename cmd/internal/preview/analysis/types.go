package analysis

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

// FileThunkData holds one file's worth of data for per-file thunk generation.
type FileThunkData struct {
	FileName   string     // e.g. "ChildView.swift"
	AbsPath    string     // absolute path to the source file
	Types      []TypeInfo // types with computed properties/methods
	Imports    []string   // non-SwiftUI imports
	ModuleName string     // Swift module this file belongs to (e.g. "DSComponents"); empty = main module
}

// Members returns the Replacement.Member of every member in the file.
func (f FileThunkData) Members() map[int]bool {
	members := make(map[int]bool)
	for _, t := range f.Types {
		for _, p := range t.Properties {
			members[p.Member] = true
		}
		for _, m := range t.Methods {
			members[m.Member] = true
		}
	}
	return members
}

// Restrict returns the file with only the given members (Replacement.Member values).
// Types without any remaining member are dropped.
func (f FileThunkData) Restrict(members map[int]bool) FileThunkData {
	var types []TypeInfo
	for _, t := range f.Types {
		var properties []PropertyInfo
		for _, p := range t.Properties {
			if members[p.Member] {
				properties = append(properties, p)
			}
		}
		var methods []MethodInfo
		for _, m := range t.Methods {
			if members[m.Member] {
				methods = append(methods, m)
			}
		}
		if len(properties) > 0 || len(methods) > 0 {
			t.Properties, t.Methods = properties, methods
			types = append(types, t)
		}
	}
	f.Types = types
	return f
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
