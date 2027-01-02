package analysis

import (
	"cmp"
	"fmt"
	"regexp"
	"slices"
	"strings"

	pb "github.com/k-kohey/axe/internal/preview/analysisproto"
)

// memberKey is what the parser and the Index Store agree on about a member. Overloads share it,
// and so do the alternatives in the branches of an #if.
type memberKey struct {
	typeName string // fully qualified
	kind     pb.MemberSourceKind
	static   bool   // always false for subscripts, because the Index Store does not tell
	name     string // without parameter labels
}

func parsedMemberKey(m *pb.MemberSource) memberKey {
	// The parser keeps the backticks of escaped identifiers, because thunks need them.
	unescape := func(s string) string { return strings.ReplaceAll(s, "`", "") }
	static := m.GetIsStatic() && m.GetKind() != pb.MemberSourceKind_MEMBER_SOURCE_KIND_SUBSCRIPT
	return memberKey{unescape(m.GetTypeName()), m.GetKind(), static, unescape(m.GetName())}
}

// indexedMemberKey returns false for members that the parser does not report.
func indexedMemberKey(typeName string, m *pb.IndexMemberInfo) (memberKey, bool) {
	key := memberKey{typeName: typeName, name: m.GetName()}
	// An escaped name can contain parentheses, too: func `show (all)`(_ name: String).
	withoutLabels := key.name
	if i := strings.LastIndex(key.name, "("); i >= 0 {
		withoutLabels = key.name[:i]
	}
	switch m.GetKind() {
	case pb.MemberKind_MEMBER_KIND_INSTANCE_METHOD, pb.MemberKind_MEMBER_KIND_FUNCTION:
		key.name = withoutLabels
		key.kind = pb.MemberSourceKind_MEMBER_SOURCE_KIND_METHOD
		return key, true
	case pb.MemberKind_MEMBER_KIND_STATIC_METHOD:
		key.name = withoutLabels
		key.kind, key.static = pb.MemberSourceKind_MEMBER_SOURCE_KIND_METHOD, true
		return key, true
	case pb.MemberKind_MEMBER_KIND_INSTANCE_PROPERTY, pb.MemberKind_MEMBER_KIND_VARIABLE:
		key.kind = pb.MemberSourceKind_MEMBER_SOURCE_KIND_PROPERTY
		if withoutLabels == "subscript" && key.name != withoutLabels { // named "subscript(_:)"
			key.name, key.kind = withoutLabels, pb.MemberSourceKind_MEMBER_SOURCE_KIND_SUBSCRIPT
		}
		return key, m.GetIsComputed()
	case pb.MemberKind_MEMBER_KIND_STATIC_PROPERTY:
		key.kind, key.static = pb.MemberSourceKind_MEMBER_SOURCE_KIND_PROPERTY, true
		return key, m.GetIsComputed()
	default:
		return memberKey{}, false
	}
}

func groupIndexedMembers(index *pb.IndexFileData) map[memberKey][]*pb.IndexMemberInfo {
	groups := make(map[memberKey][]*pb.IndexMemberInfo)
	add := func(typeName string, members []*pb.IndexMemberInfo) {
		for _, m := range members {
			if key, ok := indexedMemberKey(typeName, m); ok {
				groups[key] = append(groups[key], m)
			}
		}
	}
	for _, t := range index.GetTypes() {
		add(t.GetName(), t.GetMembers())
	}
	add("", index.GetGlobals())
	inSourceOrder := func(a, b *pb.IndexMemberInfo) int {
		return cmp.Or(cmp.Compare(a.GetLine(), b.GetLine()), cmp.Compare(a.GetColumn(), b.GetColumn()))
	}
	for key, group := range groups {
		slices.SortFunc(group, inSourceOrder)
		// A file that belongs to several targets is indexed once for each of them.
		groups[key] = slices.CompactFunc(group, func(a, b *pb.IndexMemberInfo) bool { return inSourceOrder(a, b) == 0 })
	}
	return groups
}

// mapMembers finds out which of the parsed members the last build contains, by their positions.
// ambiguous are those that it may or may not contain.
//
// The file can be newer than the build, so its lines may have moved. They are only compared where
// nothing else tells members apart, and not at all if other members show that they have moved.
// That leaves two ways to pick the wrong branch of an #if:
//   - The file has no computed member or method behind the edit except in such branches, and the
//     edit moved them by exactly the distance between two of them.
//   - The index describes another configuration than the build, see currentUnits in the index reader.
func mapMembers(index *pb.IndexFileData, members []*pb.MemberSource) (built, ambiguous map[int]bool) {
	declared := make(map[memberKey][]int)
	for i, m := range members {
		key := parsedMemberKey(m)
		declared[key] = append(declared[key], i)
	}

	built = make(map[int]bool)
	linesMoved := false
	type leftover struct {
		key  memberKey
		line int32
	}
	var leftovers []leftover
	for key, group := range groupIndexedMembers(index) {
		if len(group) != len(declared[key]) {
			for _, m := range group {
				leftovers = append(leftovers, leftover{key, m.GetLine()})
			}
			continue
		}
		for i, m := range group {
			position := declared[key][i]
			built[position] = true
			linesMoved = linesMoved || members[position].GetLine() != m.GetLine()
		}
	}

	// Leftovers are alternatives in #if branches, members of extensions that spell their type in
	// another way than the index (extension [Int], type aliases), and members that a macro adds.
	unpaired := func(l leftover) []int {
		var positions []int
		for i, m := range members {
			key := parsedMemberKey(m)
			if (key.typeName == "") != (l.key.typeName == "") {
				continue // one of them is at the top level
			}
			key.typeName = l.key.typeName
			if !built[i] && key == l.key {
				positions = append(positions, i)
			}
		}
		return positions
	}
	if !linesMoved {
		leftovers = slices.DeleteFunc(leftovers, func(l leftover) bool {
			for _, i := range unpaired(l) {
				if members[i].GetLine() == l.line {
					built[i] = true
					return true
				}
			}
			return false
		})
	}
	ambiguous = make(map[int]bool)
	for _, l := range leftovers {
		for _, i := range unpaired(l) {
			ambiguous[i] = true
		}
	}
	return built, ambiguous
}

var asyncType = regexp.MustCompile(`\basync\b`)

// canReplace reports whether a thunk can replace m with its current code.
//
// All thunks are compiled in one swiftc call, so they share one set of flags, that of the app's
// module. Local packages are built without the app's compilation conditions and with
// SWIFT_PACKAGE, so an #if in a body could take another branch in the thunk. They may also
// disagree on NonisolatedNonsendingByDefault, which changes the symbol of a property or subscript
// with an async function type: its replacement compiles but never runs. (For functions, swiftc
// reports that.) Such members are left to a rebuild.
func (f FileThunkData) canReplace(m *pb.MemberSource) bool {
	if m.GetUnreplaceable() {
		return false
	}
	if !f.foreignFlags {
		return true
	}
	hasCondition := func(b *pb.MemberBody) bool { return strings.Contains(b.GetSource(), "#if") }
	isFunction := m.GetKind() == pb.MemberSourceKind_MEMBER_SOURCE_KIND_METHOD
	return !slices.ContainsFunc(m.GetBodies(), hasCondition) &&
		(isFunction || !asyncType.MatchString(memberSignature(m)))
}

// typesWith returns the members at the given positions that a thunk can replace, by type and in
// source order.
func (f FileThunkData) typesWith(positions map[int]bool, index *pb.IndexFileData, parsed *pb.ParseResult) []TypeInfo {
	var types []TypeInfo
	for position, m := range parsed.GetMemberSources() {
		if !positions[position] || !f.canReplace(m) {
			continue
		}
		i := slices.IndexFunc(types, func(t TypeInfo) bool { return t.Name == m.GetTypeName() })
		if i < 0 {
			i = len(types)
			types = append(types, newTypeInfo(m.GetTypeName(), index, parsed))
		}
		types[i].Members = append(types[i].Members, newMember(position, m))
	}
	return types
}

func newTypeInfo(name string, index *pb.IndexFileData, parsed *pb.ParseResult) TypeInfo {
	info := TypeInfo{Name: name}
	for _, t := range index.GetTypes() { // the type and its extensions
		if t.GetName() != name {
			continue
		}
		if t.GetKind() != pb.TypeKind_TYPE_KIND_UNKNOWN {
			info.Kind = protoKindToString[t.GetKind()]
			info.AccessLevel = t.GetAccessLevel()
		}
		info.InheritedTypes = t.GetInheritedTypes() // the same for all of them
	}
	if level, ok := parsed.GetTypeAccessLevels()[name]; ok {
		info.AccessLevel = level
	}
	return info
}

func newMember(position int, m *pb.MemberSource) Member {
	member := Member{
		Position:  position,
		Line:      int(m.GetLine()),
		Kind:      m.GetKind(),
		Static:    m.GetIsStatic(),
		Name:      m.GetName(),
		Selector:  cmp.Or(m.GetSelector(), m.GetName()),
		Modifiers: m.GetModifiers(),
		Signature: memberSignature(m),
		Context: ExtensionContext{
			Attributes:   m.GetContextAttributes(),
			Requirements: m.GetContextRequirements(),
		},
	}
	for _, b := range m.GetBodies() {
		member.Bodies = append(member.Bodies, Body{
			Accessor: b.GetAccessor(), Line: int(b.GetLine()), EndLine: int(b.GetEndLine()), Source: b.GetSource(),
		})
	}
	return member
}

func memberSignature(m *pb.MemberSource) string {
	if m.GetKind() == pb.MemberSourceKind_MEMBER_SOURCE_KIND_PROPERTY {
		return ": " + m.GetTypeExpr()
	}
	return m.GetSignature()
}

// Update returns the file with the code that its members have now. It fails when a member is not
// at its position anymore or cannot be replaced with its new code, so that only a rebuild can
// bring the change in.
func (f FileThunkData) Update() (FileThunkData, error) {
	result, err := swiftParse(f.AbsPath)
	if err != nil {
		return FileThunkData{}, fmt.Errorf("parsing source file: %w", err)
	}
	members := result.GetMemberSources()

	f.Imports = result.GetImports()
	f.Types = slices.Clone(f.Types)
	for i, t := range f.Types {
		t.Members = slices.Clone(t.Members)
		for j, old := range t.Members {
			var updated Member
			if old.Position < len(members) && f.canReplace(members[old.Position]) &&
				members[old.Position].GetTypeName() == t.Name {
				updated = newMember(old.Position, members[old.Position])
			}
			if updated.Kind != old.Kind || updated.Static != old.Static || updated.Selector != old.Selector {
				return FileThunkData{}, fmt.Errorf("%s in %s has changed in a way that needs a rebuild", t.FullName(old), f.AbsPath)
			}
			t.Members[j] = updated
		}
		f.Types[i] = t
	}
	return f, nil
}
