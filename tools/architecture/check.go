package architecture

import (
	"cmp"
	"fmt"
	"go/build"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// check.go reports a single actionable reason at each rejected import site.

type violation struct {
	File   string
	Line   int
	Import string
	Reason string
}

func check(sources []source) ([]violation, error) {
	if len(sources) == 0 {
		return nil, fmt.Errorf("架构检查没有读取到任何手写 Go 文件")
	}
	standard, err := standardRoots()
	if err != nil {
		return nil, err
	}
	var violations []violation
	for _, file := range sources {
		l := locate(file.Path)
		l.integration = file.Integration
		for _, imp := range file.Imports {
			root, _, _ := strings.Cut(imp.Path, "/")
			if reason := l.reject(imp.Path, standard[root]); reason != "" {
				violations = append(violations, violation{file.Path, imp.Line, imp.Path, reason})
			}
		}
	}
	slices.SortFunc(violations, func(a, b violation) int {
		return cmp.Or(
			cmp.Compare(a.File, b.File),
			cmp.Compare(a.Line, b.Line),
			cmp.Compare(a.Import, b.Import),
			cmp.Compare(a.Reason, b.Reason),
		)
	})
	return slices.Compact(violations), nil
}

// A missing domain name does not make a third-party module part of Go.
func standardRoots() (map[string]bool, error) {
	entries, err := os.ReadDir(filepath.Join(build.Default.GOROOT, "src"))
	if err != nil {
		return nil, err
	}
	roots := map[string]bool{}
	for _, entry := range entries {
		if entry.IsDir() {
			roots[entry.Name()] = true
		}
	}
	if len(roots) == 0 {
		return nil, fmt.Errorf("未找到 Go 标准库目录")
	}
	return roots, nil
}
