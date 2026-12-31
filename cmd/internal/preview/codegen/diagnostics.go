package codegen

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"github.com/k-kohey/axe/internal/preview/analysis"
)

// CompileError reports that swiftc rejected a thunk.
type CompileError struct {
	Err    error
	Output string // swiftc's combined output
}

func (e *CompileError) Error() string { return fmt.Sprintf("compiling thunk: %v\n%s", e.Err, e.Output) }
func (e *CompileError) Unwrap() error { return e.Err }

var compilerErrorRe = regexp.MustCompile(`(?m)^(/.+?):(\d+):\d+: error: `)

// FailingMembers traces compiler errors back to the members whose replacement caused them.
// It returns Replacement.Member values keyed by FileThunkData.AbsPath. When an error is in a
// per-file thunk but outside of any member (e.g. an import), all members of that file are
// returned. Errors in the main thunk belong to no member and are ignored. That includes those in
// the #Preview, which have a line of the original file.
//
// thunkDir and reloadCounter must be the ones the thunks were generated with.
func (e *CompileError) FailingMembers(files []analysis.FileThunkData, thunkDir string, reloadCounter int) map[string]map[int]bool {
	fileOf := make(map[string]analysis.FileThunkData)
	for i, path := range PerFileThunkPaths(files, thunkDir, reloadCounter) {
		if path != "" {
			fileOf[path] = files[i]
			fileOf[files[i].AbsPath] = files[i]
		}
	}

	failing := make(map[string]map[int]bool)
	for _, match := range compilerErrorRe.FindAllStringSubmatch(e.Output, -1) {
		path := match[1]
		file, ok := fileOf[path]
		if !ok {
			continue
		}
		line, err := strconv.Atoi(match[2])
		if err != nil {
			continue
		}
		members := file.Members()
		if path == file.AbsPath {
			members = membersAt(file, line)
		}
		if len(members) == 0 {
			continue
		}
		if failing[file.AbsPath] == nil {
			failing[file.AbsPath] = make(map[int]bool)
		}
		for m := range members {
			failing[file.AbsPath][m] = true
		}
	}
	return failing
}

// membersAt returns the members of file that the given line of the original source belongs to.
func membersAt(file analysis.FileThunkData, line int) map[int]bool {
	members := make(map[int]bool)
	start := 0
	check := func(r analysis.Replacement, bodyLine int, source string) {
		// The thunk's closing brace follows on the line after the body, which in the original
		// may already be the next member. The member that starts last is the better match.
		end := bodyLine + strings.Count(source, "\n") + 1
		if line < r.Line || line > end || r.Line < start {
			return
		}
		if r.Line > start {
			start = r.Line
			clear(members)
		}
		members[r.Member] = true
	}
	for _, t := range file.Types {
		for _, p := range t.Properties {
			check(p.Replacement, p.BodyLine, p.Source)
		}
		for _, m := range t.Methods {
			check(m.Replacement, m.BodyLine, m.Source)
		}
	}
	return members
}
