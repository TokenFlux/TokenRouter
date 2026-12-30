//go:build !windows

package provider

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/TokenFlux/TokenRouter/internal/backup"
)

// failedRestoreReader reports an injected input error after earlier archive bytes are consumed.
type failedRestoreReader struct{}

// TestRestoreActivityPrefixChecksWholeInput captures the restore command's flags
// and prefixed stdin using a shell psql shim. It checks transaction-option requests,
// empty-input rejection, and propagation of a tail read failure; the shim does
// not execute SQL or demonstrate a database rollback.
func TestRestoreActivityPrefixChecksWholeInput(t *testing.T) {
	dir := t.TempDir()
	inputPath, argsPath := filepath.Join(dir, "input.sql"), filepath.Join(dir, "args")
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("TR_TEST_RESTORE_INPUT", inputPath)
	t.Setenv("TR_TEST_RESTORE_ARGS", argsPath)
	// Substitute a client that records argv and stdin instead of connecting to a
	// database, keeping these assertions focused on process construction and archive input handling.
	require.NoError(t, os.WriteFile(filepath.Join(dir, "psql"), []byte("#!/bin/sh\nprintf '%s\\n' \"$@\" > \"$TR_TEST_RESTORE_ARGS\"\ncat > \"$TR_TEST_RESTORE_INPUT\"\n"), 0o755))
	dumper := NewPgDumper(DatabaseOptions{DBName: "test", Port: 5432})
	const archive = "SELECT 'archive';\n"
	require.NoError(t, dumper.Restore(context.Background(), strings.NewReader(archive)))
	input, err := os.ReadFile(inputPath)
	require.NoError(t, err)
	require.Equal(t, "DROP TABLE IF EXISTS public.usage_user_activity;\nDROP TABLE IF EXISTS public.user_admin_roles, public.admin_access_versions, public.admin_role_permissions, public.admin_roles;\n"+archive, string(input))
	args, err := os.ReadFile(argsPath)
	require.NoError(t, err)
	require.Contains(t, string(args), "--single-transaction")
	require.Contains(t, string(args), "--set=ON_ERROR_STOP=1")
	require.ErrorIs(t, dumper.Restore(context.Background(), strings.NewReader("")), io.EOF)
	err = dumper.Restore(context.Background(), io.MultiReader(strings.NewReader(archive), failedRestoreReader{}))
	require.ErrorContains(t, err, "archive read failed")
}

// Read returns the fixture's tail-input failure without consuming any bytes.
func (failedRestoreReader) Read([]byte) (int, error) {
	return 0, errors.New("archive read failed")
}

// TestDumpCapturesBoundedStderr exercises pg_dump shims that emit concise and
// oversized stderr output on failure, as well as warnings on success. Failure
// errors must include retained stderr up to the cap without hanging, and success
// or repeated Close calls must preserve their expected results.
func TestDumpCapturesBoundedStderr(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	script := `#!/bin/sh
printf 'SELECT 1;\n'
case "$TR_TEST_DUMP_MODE" in
  fail)
    printf 'pg_dump: error: connection refused\n' >&2
    exit 1
    ;;
  overflow)
    i=0
    while [ "$i" -lt 400 ]; do
      printf '0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef' >&2
      i=$((i + 1))
    done
    exit 2
    ;;
  warn)
    printf 'pg_dump: warning: harmless notice\n' >&2
    exit 0
    ;;
esac
`
	require.NoError(t, os.WriteFile(filepath.Join(dir, "pg_dump"), []byte(script), 0o755))
	dumper := NewPgDumper(DatabaseOptions{DBName: "test", Port: 5432})

	t.Setenv("TR_TEST_DUMP_MODE", "fail")
	reader, err := dumper.Dump(context.Background(), backup.BackupDumpOptions{})
	require.NoError(t, err)
	out, err := io.ReadAll(reader)
	require.NoError(t, err)
	require.Equal(t, "SELECT 1;\n", string(out))
	closeErr := reader.Close()
	require.ErrorContains(t, closeErr, "pg_dump: error: connection refused")
	require.Equal(t, closeErr, reader.Close())

	t.Setenv("TR_TEST_DUMP_MODE", "overflow")
	reader, err = dumper.Dump(context.Background(), backup.BackupDumpOptions{})
	require.NoError(t, err)
	_, err = io.Copy(io.Discard, reader)
	require.NoError(t, err)
	closeErr = reader.Close()
	require.ErrorContains(t, closeErr, "(truncated)")
	require.LessOrEqual(t, len(closeErr.Error()), pgDumpStderrMaxBytes+128)

	t.Setenv("TR_TEST_DUMP_MODE", "warn")
	reader, err = dumper.Dump(context.Background(), backup.BackupDumpOptions{})
	require.NoError(t, err)
	_, err = io.Copy(io.Discard, reader)
	require.NoError(t, err)
	require.NoError(t, reader.Close())
}
