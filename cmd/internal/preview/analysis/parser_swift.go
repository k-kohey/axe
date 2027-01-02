package analysis

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sync"
	"time"

	pb "github.com/k-kohey/axe/internal/preview/analysisproto"
	"github.com/k-kohey/axe/internal/procgroup"
	"google.golang.org/protobuf/encoding/protojson"
)

// parseCacheEntry holds a cached parse result for a single file.
type parseCacheEntry struct {
	modTime int64
	result  *pb.ParseResult
}

// parseCache caches results of swiftParse keyed by file path + modTime
// to avoid redundant subprocess invocations.
var parseCache struct {
	sync.Mutex
	entries map[string]*parseCacheEntry
}

// ResetCache clears the parse cache. Used in tests where files are
// overwritten rapidly and modTime may not change.
func ResetCache() {
	parseCache.Lock()
	parseCache.entries = nil
	parseCache.Unlock()
}

// swiftParse invokes the axe-parser CLI on the given file and returns the
// parsed result. Results are cached per file path + modification time.
func swiftParse(path string) (*pb.ParseResult, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, fmt.Errorf("stat %s: %w", path, err)
	}
	modTime := info.ModTime().UnixNano()

	parseCache.Lock()
	if entry, ok := parseCache.entries[path]; ok && entry.modTime == modTime && entry.result != nil {
		cached := entry.result
		parseCache.Unlock()
		slog.Debug("Swift parse cache hit", "path", path)
		return cached, nil
	}
	parseCache.Unlock()

	result, err := runParser(path)
	if err != nil {
		return nil, err
	}

	parseCache.Lock()
	if parseCache.entries == nil {
		parseCache.entries = make(map[string]*parseCacheEntry)
	}
	parseCache.entries[path] = &parseCacheEntry{modTime: modTime, result: result}
	parseCache.Unlock()

	return result, nil
}

func runParser(path string) (*pb.ParseResult, error) {
	binPath, err := ensureSwiftParser()
	if err != nil {
		return nil, fmt.Errorf("ensuring swift parser: %w", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cmd := procgroup.Command(ctx, binPath, "parse", path)
	out, err := cmd.Output()
	if err != nil {
		if ee, ok := errors.AsType[*exec.ExitError](err); ok {
			return nil, fmt.Errorf("axe-parser failed: %w\n%s", err, ee.Stderr)
		}
		return nil, fmt.Errorf("running axe-parser: %w", err)
	}

	var result pb.ParseResult
	if err := protojson.Unmarshal(out, &result); err != nil {
		return nil, fmt.Errorf("decoding axe-parser output: %w", err)
	}
	return &result, nil
}

// protoKindToString maps proto TypeKind enum to the string representation
// used by the internal TypeInfo type.
var protoKindToString = map[pb.TypeKind]string{
	pb.TypeKind_TYPE_KIND_UNKNOWN: "unknown",
	pb.TypeKind_TYPE_KIND_STRUCT:  "struct",
	pb.TypeKind_TYPE_KIND_CLASS:   "class",
	pb.TypeKind_TYPE_KIND_ENUM:    "enum",
	pb.TypeKind_TYPE_KIND_ACTOR:   "actor",
}

// convertPreviewBlocks converts proto PreviewBlocks to internal PreviewBlocks.
func convertPreviewBlocks(protoBlocks []*pb.PreviewBlock) []PreviewBlock {
	blocks := make([]PreviewBlock, 0, len(protoBlocks))
	for _, block := range protoBlocks {
		blocks = append(blocks, PreviewBlock{
			StartLine: int(block.GetStartLine()),
			Title:     block.GetTitle(),
			Source:    block.GetSource(),
		})
	}
	return blocks
}

// SourceFile is DependencyFile for the previewed file. It fails when the file has neither a View
// nor a #Preview.
func SourceFile(path string, cache *IndexStoreCache, flagsModule string) (FileThunkData, error) {
	file, err := DependencyFile(path, cache, flagsModule)
	if err != nil {
		return FileThunkData{}, err
	}
	for _, t := range slices.Concat(file.Types, file.Ambiguous) {
		if t.IsView() && slices.ContainsFunc(t.Members, func(m Member) bool { return m.Selector == "body" && !m.Static }) {
			return file, nil
		}
	}
	previews, err := PreviewBlocks(path)
	if err != nil {
		return FileThunkData{}, err
	}
	if len(previews) == 0 {
		return FileThunkData{}, ExplainMissing(path, fmt.Errorf("no type conforming to View with body property found in %s", path))
	}
	return file, nil
}

// DependencyFile returns what a thunk can replace in the file at path. Only members in the last
// build can be replaced, so that is nothing when cache does not know the file. flagsModule is
// the module whose compiler flags the thunk is compiled with ("" = that of the file).
func DependencyFile(path string, cache *IndexStoreCache, flagsModule string) (FileThunkData, error) {
	result, err := swiftParse(path)
	if err != nil {
		return FileThunkData{}, fmt.Errorf("parsing source file: %w", err)
	}
	file := FileThunkData{FileName: filepath.Base(path), AbsPath: path, Imports: result.GetImports()}
	if cache == nil {
		return file, nil
	}
	index := cache.FileData(path)
	if index == nil {
		return file, nil
	}
	file.ModuleName = index.GetModuleName()
	file.foreignFlags = flagsModule != "" && file.ModuleName != "" && file.ModuleName != flagsModule
	built, ambiguous := mapMembers(index, result.GetMemberSources())
	file.Types = file.typesWith(built, index, result)
	file.Ambiguous = file.typesWith(ambiguous, index, result)
	for _, t := range file.Ambiguous {
		for _, m := range t.Members {
			slog.Debug("Index Store does not tell whether this declaration is in the last build",
				"member", t.FullName(m), "path", path, "line", m.Line)
		}
	}
	return file, nil
}

// FindPreview returns the #Preview block of the source file that selector names.
func FindPreview(path, selector string) (PreviewBlock, error) {
	blocks, err := PreviewBlocks(path)
	if err != nil {
		return PreviewBlock{}, err
	}
	block, err := SelectPreview(blocks, selector)
	if err != nil {
		return PreviewBlock{}, ExplainMissing(path, fmt.Errorf("%s: %w", filepath.Base(path), err))
	}
	return block, nil
}

// unreadLine returns the first line of the file at path that the parser does not understand, or 0. The
// parser goes on without an error, but can miss members and previews, sometimes all in the file.
func unreadLine(path string) int {
	result, err := swiftParse(path)
	if err != nil {
		return 0 // whoever needs the file reports this
	}
	return int(result.GetUnreadLine())
}

// ExplainMissing adds to err, which tells that something is missing in the file at path, that it may only be missing
// for the parser.
func ExplainMissing(path string, err error) error {
	if line := unreadLine(path); line > 0 {
		return fmt.Errorf("%w; axe may have missed it, because it does not understand line %d: "+
			"fix the code, or update axe if it is valid in a new version of Swift", err, line)
	}
	return err
}

// WarnAboutUnread tells the user if the parser does not understand all of the file at path. Use it for code that
// compiles or is about to be compiled: while the user edits, the compiler explains mistakes better.
func WarnAboutUnread(path string) {
	if line := unreadLine(path); line > 0 {
		slog.Warn("axe does not understand all of the Swift syntax in this file. Previews may be missing, and edits may "+
			"rebuild the app instead of being hot-reloaded. Look for an update of axe", "path", path, "line", line)
	}
}

// PreviewBlocks extracts all #Preview { ... } blocks from the source file.
func PreviewBlocks(path string) ([]PreviewBlock, error) {
	result, err := swiftParse(path)
	if err != nil {
		return nil, fmt.Errorf("parsing preview blocks: %w", err)
	}

	blocks := convertPreviewBlocks(result.GetPreviews())
	for _, b := range blocks {
		slog.Debug("Found #Preview block", "line", b.StartLine, "title", b.Title)
	}

	return blocks, nil
}

// Snapshot captures the code of a source file, split by whether hot reload can update it.
// The zero value matches no file.
type Snapshot struct {
	skeleton string     // hash of everything outside of member and #Preview bodies
	bodies   [][]string // those of each member that are not part of the skeleton, by Member.Position
}

// TakeSnapshot captures the current code of a source file.
func TakeSnapshot(path string) (Snapshot, error) {
	result, err := swiftParse(path)
	if err != nil {
		return Snapshot{}, fmt.Errorf("taking snapshot: %w", err)
	}
	return newSnapshot(result), nil
}

// SnapshotOf captures code that is not in its source file anymore.
func SnapshotOf(code []byte) (Snapshot, error) {
	dir, err := os.MkdirTemp("", "axe-snapshot")
	if err != nil {
		return Snapshot{}, fmt.Errorf("taking snapshot: %w", err)
	}
	defer func() { _ = os.RemoveAll(dir) }()
	path := filepath.Join(dir, "Snapshot.swift")
	if err := os.WriteFile(path, code, 0o600); err != nil {
		return Snapshot{}, fmt.Errorf("taking snapshot: %w", err)
	}
	result, err := runParser(path)
	if err != nil {
		return Snapshot{}, fmt.Errorf("taking snapshot: %w", err)
	}
	return newSnapshot(result), nil
}

func newSnapshot(result *pb.ParseResult) Snapshot {
	s := Snapshot{skeleton: result.GetSkeletonHash()}
	for _, m := range result.GetMemberSources() {
		var bodies []string
		for _, b := range m.GetBodies() {
			bodies = append(bodies, b.GetSource())
		}
		s.bodies = append(s.bodies, bodies)
	}
	return s
}

// DiffersOnlyInBodies reports whether s and old are the same apart from bodies.
func (s Snapshot) DiffersOnlyInBodies(old Snapshot) bool { return s.skeleton == old.skeleton }

// DiffersOnlyIn reports whether s and old are the same apart from the bodies of the members at the
// given positions (see Member.Position) and #Preview bodies.
func (s Snapshot) DiffersOnlyIn(positions map[int]bool, old Snapshot) bool {
	if s.skeleton != old.skeleton || len(s.bodies) != len(old.bodies) {
		return false
	}
	same := s.SameBodies(old)
	for i := range s.bodies {
		if !positions[i] && !same[i] {
			return false
		}
	}
	return true
}

// SameBodies returns the positions of the members (see Member.Position) that have the same code in
// s and old. That is only known if they differ in nothing but bodies.
func (s Snapshot) SameBodies(old Snapshot) map[int]bool {
	same := make(map[int]bool)
	if s.skeleton != old.skeleton || len(s.bodies) != len(old.bodies) {
		return same
	}
	for i, bodies := range s.bodies {
		same[i] = slices.Equal(bodies, old.bodies[i])
	}
	return same
}

// SourceImports extracts import statements from a Swift source file.
// Unlike SourceFile, it does not require Index Store or View conformance.
func SourceImports(path string) ([]string, error) {
	result, err := swiftParse(path)
	if err != nil {
		return nil, fmt.Errorf("parsing imports: %w", err)
	}
	return result.GetImports(), nil
}
