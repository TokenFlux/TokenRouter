package architecture

import (
	"sync"
	"testing"
)

// architecture_test.go shares one immutable backend snapshot across the
// dependency, role coverage and grant-consumer checks in this test run.

var scanBackend = sync.OnceValues(func() ([]source, error) {
	return scan("../../backend")
})

func backendSources(t *testing.T) []source {
	t.Helper()
	files, err := scanBackend()
	if err != nil {
		t.Fatal(err)
	}
	return files
}

func TestArchitecture(t *testing.T) {
	sources := backendSources(t)
	violations, err := check(sources)
	if err != nil {
		t.Fatal(err)
	}
	for _, violation := range violations {
		t.Errorf("%s:%d: %s：%s", violation.File, violation.Line, violation.Import, violation.Reason)
	}
	t.Logf("已检查 %d 个手写 Go 文件，包含测试、构建标签和平台文件", len(sources))
}
