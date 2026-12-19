package backup

import (
	"cmp"
	"context"
	"encoding/json"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// Backup setup samples time separately for metadata and dated object placement,
// so crossing midnight can give the filename and storage directory different dates.
// Event-recording fixtures make initial persistence and archive execution order
// observable, including the distinct synchronous and asynchronous responses to
// content-selection or record-write failure.

const (
	// Test setting aliases let the external test package seed legacy and current
	// destinations and inspect the same persisted record key used by the service.
	TestSettingKeyBackupS3Config      = settingKeyBackupS3Config
	TestSettingKeyBackupStorageConfig = settingKeyBackupStorageConfig
	TestSettingKeyBackupRecords       = settingKeyBackupRecords
)

var (
	// SQL DDL patterns match table lifecycle statements after comments and single-quoted
	// literals are blanked out by stripSQLCommentsAndStrings.
	migrationCreateTableRe = regexp.MustCompile(`(?i)\bCREATE\s+(?:(TEMP|TEMPORARY)\s+)?(?:UNLOGGED\s+)?TABLE\s+(?:IF\s+NOT\s+EXISTS\s+)?([a-zA-Z_][a-zA-Z0-9_."$]*)`)
	migrationDropTableRe   = regexp.MustCompile(`(?i)\bDROP\s+TABLE\s+(?:IF\s+EXISTS\s+)?([^;]+)`)
	migrationRenameTableRe = regexp.MustCompile(`(?i)\bALTER\s+TABLE\s+(?:IF\s+EXISTS\s+)?(?:ONLY\s+)?([a-zA-Z_][a-zA-Z0-9_."$]*)\s+RENAME\s+TO\s+([a-zA-Z_][a-zA-Z0-9_."$]*)`)
	migrationAlterTableRe  = regexp.MustCompile(`(?i)\bALTER\s+TABLE\s+(?:IF\s+EXISTS\s+)?(?:ONLY\s+)?([a-zA-Z_][a-zA-Z0-9_."$]*)([^;]*);`)
	migrationReferencesRe  = regexp.MustCompile(`(?i)\bREFERENCES\s+([a-zA-Z_][a-zA-Z0-9_."$]*)`)
	migrationIdentRe       = regexp.MustCompile(`^[a-zA-Z_][a-zA-Z0-9_."$]*`)
	// migrationDynamic282Tables lists the exact five tables renamed by the EXECUTE format loop
	// in 282_rename_accounts_to_providers.sql.
	migrationDynamic282Tables = []string{
		"accounts",
		"account_groups",
		"pricing_config_account_stats_pricing_rules",
		"pricing_config_account_stats_model_pricing",
		"pricing_config_account_stats_pricing_intervals",
	}
)

// migrationForeignKey represents a directed foreign key from child to parent table.
type migrationForeignKey struct {
	child  string // referencing table name without schema prefix
	parent string // referenced table name without schema prefix
}

// migrationTableSchema holds the live public tables and foreign keys reconstructed
// by replaying ordered SQL migrations.
type migrationTableSchema struct {
	tables      map[string]struct{}              // live lowercase table names
	foreignKeys map[migrationForeignKey]struct{} // deduplicated foreign-key edges
}

// backupRecordSettings records settings access and attempted record saves for
// ordering assertions.
type backupRecordSettings struct {
	runtimeSettings // delegated settings storage fixture
	// events shares the clock and archive event list. Tests wait for workers
	// before reading it because these fixture appends have no independent synchronization.
	events *[]string
	// records holds the first decoded record from each attempted save, including
	// attempts that the embedded settings fixture later rejects with its injected error.
	records []BackupRecord
}

// backupRecordArchive records archive entry while returning successful empty
// backup output.
type backupRecordArchive struct {
	runtimeArchive // delegated restore-counting archive fixture
	// events is the shared event list appended during Write. Its test owner
	// reads only after synchronous work or the service wait group has completed.
	events *[]string
}

type backupTestSettingStub struct{}

// TestBackupInitialRecord advances the fixture clock across midnight for both
// backup entry paths. It checks initial metadata, the asynchronous response copy,
// and exact setting-read, clock-sample, record-save, and archive event ordering.
func TestBackupInitialRecord(t *testing.T) {
	for _, async := range []bool{false, true} {
		name := "sync"
		if async {
			name = "async"
		}
		t.Run(name, func(t *testing.T) {
			var events []string
			repo := &backupRecordSettings{events: &events}
			archive := &backupRecordArchive{events: &events}
			nowCalls := 0
			start := time.Date(2026, 10, 11, 23, 59, 59, 0, time.UTC)
			s := New(repo, Options{Now: func() time.Time {
				events = append(events, "now")
				nowCalls++
				// Advance in seconds so the second sample dates object placement in
				// the next day while initial metadata retains the prior day's timestamp.
				return start.Add(time.Duration(nowCalls-1) * time.Second)
			}}, nil, nil, nil, archive, nil)
			defer s.Stop()
			var record *BackupRecord
			var err error
			if async {
				record, err = s.StartBackup(context.Background(), "manual", 2)
			} else {
				record, err = s.createBackup(context.Background(), "manual", 2)
			}
			require.NoError(t, err)
			// Wait for asynchronous finalization before inspecting the unsynchronized
			// event stream and record snapshots, so every asserted phase has already completed.
			s.wg.Wait()
			require.Len(t, repo.records[0].ID, 8)
			require.Regexp(t, `^[0-9a-f]{8}$`, repo.records[0].ID)
			progress := "dumping"
			if async {
				progress = "pending"
			}
			require.Equal(t, BackupRecord{
				ID: record.ID, Status: "running", BackupType: "postgres",
				FileName: "tr_20261011_235959.sql.gz", StorageType: BackupStorageTypeLocal,
				StorageKey: "2026/10/12/tr_20261011_235959.sql.gz", TriggeredBy: "manual",
				StartedAt: "2026-10-11T23:59:59Z", ExpiresAt: "2026-10-13T23:59:59Z", Progress: progress,
			}, repo.records[0])
			wantEvents := []string{settingKeyBackupStorageConfig, settingKeyBackupS3Config, "now", "now", settingKeyBackupContentConfig}
			if async {
				wantEvents = append(wantEvents, "save:pending")
				require.Equal(t, repo.records[0], *record)
			}
			wantEvents = append(wantEvents, "save:dumping", "archive", "now", "save:")
			require.Equal(t, wantEvents, events)
		})
	}
}

// TestBackupInitialRecordFailure injects invalid content JSON or failed settings
// writes in both entry paths. It checks asynchronous rejection before archive work,
// synchronous failure metadata for invalid content, and continued synchronous
// archiving after record-write failure.
func TestBackupInitialRecordFailure(t *testing.T) {
	for _, async := range []bool{false, true} {
		for _, corrupt := range []bool{false, true} {
			var events []string
			repo := &backupRecordSettings{events: &events}
			if corrupt {
				repo.values = map[string]string{settingKeyBackupContentConfig: "invalid JSON"}
			} else {
				repo.fail = true
			}
			archive := &backupRecordArchive{events: &events}
			s := New(repo, Options{Now: func() time.Time {
				return time.Date(2026, 10, 11, 12, 0, 0, 0, time.UTC)
			}}, nil, nil, nil, archive, nil)
			var record *BackupRecord
			var err error
			if async {
				record, err = s.StartBackup(context.Background(), "manual", 0)
			} else {
				record, err = s.createBackup(context.Background(), "manual", 0)
			}
			// Finish any launched worker before observing attempted writes or changing
			// fixture lifetime, keeping this result comparison separate from shutdown cancellation effects.
			s.wg.Wait()
			s.Stop()
			if async {
				require.Error(t, err)
				require.Nil(t, record)
				require.NotContains(t, events, "archive")
			} else {
				require.Empty(t, record.ExpiresAt)
				if corrupt {
					require.ErrorIs(t, err, ErrBackupContentConfigCorrupt)
					require.Equal(t, "failed", record.Status)
					require.NotContains(t, events, "archive")
				} else {
					require.NoError(t, err)
					require.Equal(t, "completed", record.Status)
					require.Contains(t, events, "archive")
				}
			}
		}
	}
}

// GetValue logs non-record setting reads before delegating to runtimeSettings.
// Record-list reads are omitted from the event stream so the tests can compare
// setup configuration ordering separately from persistence's internal load operations.
func (r *backupRecordSettings) GetValue(ctx context.Context, key string) (string, error) {
	if key != settingKeyBackupRecords {
		*r.events = append(*r.events, key)
	}
	return r.runtimeSettings.GetValue(ctx, key)
}

// Set records the first decoded record and its progress before delegating the
// write to runtimeSettings. Callers supply nonempty record-list JSON; snapshots
// represent attempted writes even when the delegated fixture returns its
// injected persistence error.
func (r *backupRecordSettings) Set(ctx context.Context, key, value string) error {
	var records []BackupRecord
	if err := json.Unmarshal([]byte(value), &records); err != nil {
		return err
	}
	// Capture before the delegated write can fail, so the fixture distinguishes
	// an attempted initial record from a record successfully stored by runtimeSettings.
	r.records = append(r.records, records[0])
	*r.events = append(*r.events, "save:"+records[0].Progress)
	return r.runtimeSettings.Set(ctx, key, value)
}

// Write appends an archive-entry event and returns zero bytes with success.
// The shared event list is read after operation completion; this fixture ignores
// archive inputs and performs no object transfer or record callback.
func (a *backupRecordArchive) Write(_ context.Context, _ *BackupRecord, _ BackupObjectStore, _ *BackupS3Config, _ BackupDumpOptions, _ func(context.Context, *BackupRecord) error, _ func(time.Duration) (context.Context, context.CancelFunc)) (int64, error) {
	*a.events = append(*a.events, "archive")
	return 0, nil
}

// TestRestoreMustRegister makes the initial restoration-status write fail for
// a completed local record. It requires StartRestore to return an error and confirms,
// after service stop, that the archive executor never received restore work.
func TestRestoreMustRegister(t *testing.T) {
	repo := &runtimeSettings{}
	archive := &runtimeArchive{}
	s := runtimeBackup(repo, archive)
	data, err := json.Marshal([]BackupRecord{{ID: "fixture", Status: "completed", StorageType: "local", StorageKey: "fixture.gz"}})
	require.NoError(t, err)
	require.NoError(t, repo.Set(context.Background(), settingKeyBackupRecords, string(data)))
	repo.fail = true
	_, err = s.StartRestore(context.Background(), "fixture")
	require.Error(t, err)
	// Drain before asserting the restore count, so a delayed worker cannot
	// escape the observation after the initial status registration was rejected.
	s.Stop()
	require.Zero(t, archive.calls.Load())
}

// AccessSaveRecord exposes record upsert for external fixture setup and assertions.
// It delegates record-list locking and error handling to saveRecord; callers provide
// a nonnil record and keep its fields stable while the save runs.
func AccessSaveRecord(s *BackupService, c context.Context, r *BackupRecord) error {
	return s.saveRecord(c, r)
}

// AccessLoadRecords exposes locked record-list loading to external tests. Missing
// settings return no records, storage read errors propagate, and malformed JSON
// returns the service's corruption error. Callers await worker completion before
// using these decoded snapshots for final-outcome assertions.
func AccessLoadRecords(s *BackupService, c context.Context) ([]BackupRecord, error) {
	return s.loadRecords(c)
}

// AccessLoadS3 exposes the legacy configuration reader, including its decrypted
// secret, for external assertions. Missing settings return nil; decryption failure
// retains stored text. External fixtures use this reader to inspect credential
// compatibility separately from public getter redaction.
func AccessLoadS3(s *BackupService, c context.Context) (*BackupS3Config, error) {
	return s.loadS3Config(c)
}

// AccessLoadStorage exposes the unified configuration reader, including its
// decrypted S3 secret, for external assertions.
func AccessLoadStorage(s *BackupService, c context.Context) (*BackupStorageConfig, error) {
	return s.loadStorageConfig(c)
}

// AccessRecover runs stale-record recovery synchronously for external fixtures.
// The service background context controls its reads and recovery saves, while
// object cleanup uses the separate compensation budget. Callers inspect
// persisted outcomes after this recovery pass returns.
func AccessRecover(s *BackupService) { s.recoverStaleRecords() }

// AccessWait waits for the service's currently tracked operations before external
// assertions. Callers finish operation admission and worker registration first, so
// fixture reads follow completed work rather than racing a future wait-group addition.
func AccessWait(s *BackupService) { s.wg.Wait() }

// AccessBackingUp sets the local backup reservation under its mutex for conflict
// fixtures. Callers use a fresh service and account for this injected flag remaining
// set because no archive worker was launched to clear it.
func AccessBackingUp(s *BackupService) { s.opMu.Lock(); s.backingUp = true; s.opMu.Unlock() }

// AccessArchive returns the shared executor injected into the fixture service.
// External tests customize its archive part size before launching work; later
// operation calls use that same executor, so mutation is completed before workers read it.
func AccessArchive(s *BackupService) ArchiveExecutor { return s.archive }

// AccessSetMaintenanceLock replaces the maintenance claimant before external
// test operations begin. Callers avoid concurrent rebinding because this field
// is unsynchronized after construction.
func AccessSetMaintenanceLock(s *BackupService, lock MaintenanceLock) { s.maintenance = lock }

// TestPluginBusinessTablesRemainInEveryBackup disables every optional data group and checks its exclusion patterns.
// Plugin installation intent, retained KV, and ledger replay evidence must remain included under the default backup policy.
func TestPluginBusinessTablesRemainInEveryBackup(t *testing.T) {
	service := &BackupService{}
	excluded := service.buildExcludedTableData(&BackupContentConfig{})
	for _, table := range []string{"public.plugin_indexes", "public.plugin_installations", "public.plugin_kv", "public.plugin_ledger"} {
		for _, pattern := range excluded {
			matches, err := path.Match(pattern, table)
			require.NoError(t, err)
			require.False(t, matches, "%s excludes %s", pattern, table)
		}
	}
}

// TestBackupContentTableDataGroupsMatchMigrations replays backend/migrations/*.sql
// to verify that every optional backup exclusion pattern refers to a live table,
// every independent exclusion group is foreign-key closed, and payment_audit_logs
// is never excluded.
func TestBackupContentTableDataGroupsMatchMigrations(t *testing.T) {
	migrationsDir := filepath.Join("..", "..", "migrations")
	entries, err := os.ReadDir(migrationsDir)
	require.NoError(t, err)

	files := make([]string, 0, len(entries))
	for _, entry := range entries {
		if !entry.IsDir() && strings.HasSuffix(entry.Name(), ".sql") {
			files = append(files, entry.Name())
		}
	}
	sort.Strings(files)
	require.NotEmpty(t, files)

	schema := newMigrationTableSchema()
	for _, name := range files {
		raw, readErr := os.ReadFile(filepath.Join(migrationsDir, name))
		require.NoError(t, readErr, "read migration %s", name)
		schema.applySQL(string(raw))
	}

	// Ensure every reconstructed foreign key still connects two live tables so an
	// unhandled rename or drop in a future migration surfaces immediately.
	for fk := range schema.foreignKeys {
		_, childOK := schema.tables[fk.child]
		_, parentOK := schema.tables[fk.parent]
		require.True(t, childOK, "reconstructed FK %s -> %s references missing child table", fk.child, fk.parent)
		require.True(t, parentOK, "reconstructed FK %s -> %s references missing parent table", fk.child, fk.parent)
	}
	require.NotContains(t, schema.tables, "ops_retry_attempts")
	require.Contains(t, schema.tables, "payment_audit_logs")

	seenPatterns := make(map[string]string)
	for group, patterns := range backupContentTableDataGroups {
		for _, pattern := range patterns {
			require.True(t, strings.HasPrefix(pattern, "public."), "group %s pattern %q must be schema-qualified with public.", group, pattern)
			prevGroup, dup := seenPatterns[pattern]
			require.False(t, dup, "pattern %q appears in both %s and %s", pattern, prevGroup, group)
			seenPatterns[pattern] = group

			tableName := strings.TrimPrefix(pattern, "public.")
			if strings.Contains(tableName, "*") {
				// Partition wildcards such as public.usage_logs_* are valid when either a
				// live table matches or their partitioned base table exists.
				base := strings.TrimSuffix(tableName, "_*")
				_, baseOK := schema.tables[base]
				matched := baseOK
				if !matched {
					for live := range schema.tables {
						ok, matchErr := path.Match(tableName, live)
						require.NoError(t, matchErr)
						if ok {
							matched = true
							break
						}
					}
				}
				require.True(t, matched, "group %s wildcard pattern %q matches no live table or base table", group, pattern)
				continue
			}
			_, exists := schema.tables[tableName]
			require.True(t, exists, "group %s references nonexistent table %q", group, pattern)
		}

		// Each group toggle is independent, so any child referencing an excluded parent
		// must also be excluded by the same group to keep single-transaction restores valid.
		for fk := range schema.foreignKeys {
			if fk.child == fk.parent {
				continue
			}
			parentExcluded, matchErr := matchesAnyBackupPattern(patterns, "public."+fk.parent)
			require.NoError(t, matchErr)
			if !parentExcluded {
				continue
			}
			childExcluded, matchErr := matchesAnyBackupPattern(patterns, "public."+fk.child)
			require.NoError(t, matchErr)
			require.True(t, childExcluded, "group %s excludes parent public.%s without referencing child public.%s", group, fk.parent, fk.child)
		}

		excluded, matchErr := matchesAnyBackupPattern(patterns, "public.payment_audit_logs")
		require.NoError(t, matchErr)
		require.False(t, excluded, "group %s must never exclude public.payment_audit_logs", group)
	}
}

// TestParseMigrationTableSchema verifies that the lightweight SQL migration parser
// handles idempotent and repeated CREATE TABLE statements, drops, renames, altered
// foreign keys, temporary tables, comments, and quoted dynamic SQL literals.
func TestParseMigrationTableSchema(t *testing.T) {
	schema := newMigrationTableSchema()
	schema.applySQL(`
		-- CREATE TABLE ignored_comment (id BIGINT);
		/* DROP TABLE ignored_block; */
		CREATE TEMP TABLE tmp_scratch (id BIGINT);
		CREATE TABLE IF NOT EXISTS pg_temp.tmp_qualified (id BIGINT);
		CREATE TABLE IF NOT EXISTS parents (id BIGINT PRIMARY KEY);
		CREATE TABLE IF NOT EXISTS parents (id BIGINT PRIMARY KEY);
		CREATE TABLE IF NOT EXISTS children (
			id BIGINT PRIMARY KEY,
			parent_id BIGINT REFERENCES parents(id) ON DELETE CASCADE
		);
		CREATE TABLE IF NOT EXISTS ops_alert_silences (id BIGINT PRIMARY KEY);
		DROP TABLE IF EXISTS ops_alert_silences;
		CREATE TABLE IF NOT EXISTS ops_alert_silences (id BIGINT PRIMARY KEY);
		CREATE TABLE IF NOT EXISTS legacy_items (id BIGINT PRIMARY KEY);
		ALTER TABLE legacy_items RENAME TO items;
		ALTER TABLE children ADD CONSTRAINT fk_item FOREIGN KEY (id) REFERENCES items(id);
		CREATE TABLE IF NOT EXISTS creative_runs (id BIGINT PRIMARY KEY);
		ALTER TABLE creative_runs ADD COLUMN IF NOT EXISTS input_count INT NOT NULL DEFAULT 0;
		DO $$
		BEGIN
			PERFORM 'CREATE TABLE IF NOT EXISTS quoted_only (id BIGINT)';
			PERFORM 'DROP TABLE parents';
		END $$;
	`)

	require.Contains(t, schema.tables, "parents")
	require.Contains(t, schema.tables, "children")
	require.Contains(t, schema.tables, "ops_alert_silences")
	require.Contains(t, schema.tables, "items")
	require.Contains(t, schema.tables, "creative_runs")
	require.NotContains(t, schema.tables, "tmp_scratch")
	require.NotContains(t, schema.tables, "tmp_qualified")
	require.NotContains(t, schema.tables, "legacy_items")
	require.NotContains(t, schema.tables, "quoted_only")
	require.Contains(t, schema.foreignKeys, migrationForeignKey{child: "children", parent: "parents"})
	require.Contains(t, schema.foreignKeys, migrationForeignKey{child: "children", parent: "items"})

	// Dropping a parent removes its table and incident foreign keys.
	schema.applySQL(`DROP TABLE IF EXISTS items CASCADE;`)
	require.NotContains(t, schema.tables, "items")
	require.NotContains(t, schema.foreignKeys, migrationForeignKey{child: "children", parent: "items"})
}

// newMigrationTableSchema initializes an empty reconstructed migration schema.
func newMigrationTableSchema() *migrationTableSchema {
	return &migrationTableSchema{
		tables:      make(map[string]struct{}),
		foreignKeys: make(map[migrationForeignKey]struct{}),
	}
}

// applySQL replays table creation, drop, rename, and foreign-key events from one
// migration file in source order.
func (s *migrationTableSchema) applySQL(raw string) {
	type ddlEvent struct {
		pos   int
		apply func()
	}
	clean := stripSQLCommentsAndStrings(raw)
	var events []ddlEvent

	for _, match := range migrationCreateTableRe.FindAllStringSubmatchIndex(clean, -1) {
		if match[2] != -1 {
			continue // skip TEMP / TEMPORARY tables
		}
		table, ok := normalizeSQLTableName(clean[match[4]:match[5]])
		if !ok {
			continue
		}
		stmtEnd := match[1]
		events = append(events, ddlEvent{
			pos: match[0],
			apply: func() {
				s.tables[table] = struct{}{}
				rest := strings.TrimLeft(clean[stmtEnd:], " \t\r\n")
				if !strings.HasPrefix(rest, "(") {
					return
				}
				body, found := extractParenBody(rest)
				if !found {
					return
				}
				for _, ref := range migrationReferencesRe.FindAllStringSubmatch(body, -1) {
					if parent, refOK := normalizeSQLTableName(ref[1]); refOK {
						s.foreignKeys[migrationForeignKey{child: table, parent: parent}] = struct{}{}
					}
				}
			},
		})
	}

	for _, match := range migrationDropTableRe.FindAllStringSubmatchIndex(clean, -1) {
		list := clean[match[2]:match[3]]
		events = append(events, ddlEvent{
			pos: match[0],
			apply: func() {
				for part := range strings.SplitSeq(list, ",") {
					ident := migrationIdentRe.FindString(strings.TrimSpace(part))
					table, ok := normalizeSQLTableName(ident)
					if !ok {
						continue
					}
					delete(s.tables, table)
					for fk := range s.foreignKeys {
						if fk.child == table || fk.parent == table {
							delete(s.foreignKeys, fk)
						}
					}
				}
			},
		})
	}

	for _, match := range migrationRenameTableRe.FindAllStringSubmatchIndex(clean, -1) {
		oldName, oldOK := normalizeSQLTableName(clean[match[2]:match[3]])
		newName, newOK := normalizeSQLTableName(clean[match[4]:match[5]])
		if !oldOK || !newOK {
			continue
		}
		events = append(events, ddlEvent{
			pos: match[0],
			apply: func() {
				s.renameTable(oldName, newName)
			},
		})
	}

	for _, match := range migrationAlterTableRe.FindAllStringSubmatchIndex(clean, -1) {
		table, ok := normalizeSQLTableName(clean[match[2]:match[3]])
		if !ok {
			continue
		}
		body := clean[match[4]:match[5]]
		if !migrationReferencesRe.MatchString(body) {
			continue
		}
		events = append(events, ddlEvent{
			pos: match[0],
			apply: func() {
				for _, ref := range migrationReferencesRe.FindAllStringSubmatch(body, -1) {
					if parent, refOK := normalizeSQLTableName(ref[1]); refOK {
						s.foreignKeys[migrationForeignKey{child: table, parent: parent}] = struct{}{}
					}
				}
			},
		})
	}

	// Mirror the two dynamic EXECUTE format bulk-rename loops in migrations 274 and 282.
	if pos := strings.Index(raw, "replace(item.tablename, 'channel_', 'pricing_config_')"); pos >= 0 {
		events = append(events, ddlEvent{
			pos: pos,
			apply: func() {
				var toRename []string
				for table := range s.tables {
					if strings.HasPrefix(table, "channel_") {
						toRename = append(toRename, table)
					}
				}
				sort.Strings(toRename)
				for _, oldName := range toRename {
					s.renameTable(oldName, "pricing_config_"+strings.TrimPrefix(oldName, "channel_"))
				}
			},
		})
	}
	if pos := strings.Index(raw, "ALTER TABLE public.%I RENAME TO %I', item.relname, replace(item.relname, 'account', 'provider')"); pos >= 0 {
		events = append(events, ddlEvent{
			pos: pos,
			apply: func() {
				for _, oldName := range migrationDynamic282Tables {
					s.renameTable(oldName, strings.ReplaceAll(oldName, "account", "provider"))
				}
			},
		})
	}

	slices.SortStableFunc(events, func(a, b ddlEvent) int {
		return cmp.Compare(a.pos, b.pos)
	})
	for _, ev := range events {
		ev.apply()
	}
}

// renameTable moves a table and rewrites any reconstructed foreign-key endpoints.
func (s *migrationTableSchema) renameTable(oldName, newName string) {
	if _, exists := s.tables[oldName]; !exists || oldName == newName {
		return
	}
	delete(s.tables, oldName)
	s.tables[newName] = struct{}{}
	updated := make(map[migrationForeignKey]struct{}, len(s.foreignKeys))
	for fk := range s.foreignKeys {
		if fk.child == oldName {
			fk.child = newName
		}
		if fk.parent == oldName {
			fk.parent = newName
		}
		updated[fk] = struct{}{}
	}
	s.foreignKeys = updated
}

// stripSQLCommentsAndStrings blanks SQL line/block comments and single-quoted string
// contents while keeping byte offsets intact so raw-text positions stay comparable.
func stripSQLCommentsAndStrings(sql string) string {
	out := make([]byte, len(sql))
	for i := 0; i < len(sql); {
		if sql[i] == '-' && i+1 < len(sql) && sql[i+1] == '-' {
			for i < len(sql) && sql[i] != '\n' {
				out[i] = ' '
				i++
			}
			continue
		}
		if sql[i] == '/' && i+1 < len(sql) && sql[i+1] == '*' {
			depth := 1
			out[i], out[i+1] = ' ', ' '
			i += 2
			for i < len(sql) && depth > 0 {
				if sql[i] == '/' && i+1 < len(sql) && sql[i+1] == '*' {
					depth++
					out[i], out[i+1] = ' ', ' '
					i += 2
				} else if sql[i] == '*' && i+1 < len(sql) && sql[i+1] == '/' {
					depth--
					out[i], out[i+1] = ' ', ' '
					i += 2
				} else if sql[i] == '\n' {
					out[i] = '\n'
					i++
				} else {
					out[i] = ' '
					i++
				}
			}
			continue
		}
		if sql[i] == '\'' {
			escaped := i > 0 && (sql[i-1] == 'E' || sql[i-1] == 'e') && (i == 1 || !isSQLIdentByte(sql[i-2]))
			out[i] = '\''
			i++
			for i < len(sql) {
				if escaped && sql[i] == '\\' && i+1 < len(sql) {
					out[i] = ' '
					if sql[i+1] == '\n' {
						out[i+1] = '\n'
					} else {
						out[i+1] = ' '
					}
					i += 2
					continue
				}
				if sql[i] == '\'' {
					if i+1 < len(sql) && sql[i+1] == '\'' {
						out[i], out[i+1] = ' ', ' '
						i += 2
						continue
					}
					out[i] = '\''
					i++
					break
				}
				if sql[i] == '\n' {
					out[i] = '\n'
				} else {
					out[i] = ' '
				}
				i++
			}
			continue
		}
		out[i] = sql[i]
		i++
	}
	return string(out)
}

// isSQLIdentByte reports whether b can be part of an unquoted SQL identifier.
func isSQLIdentByte(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') || b == '_'
}

// normalizeSQLTableName strips optional schema qualification and identifier quotes,
// rejecting empty or pg_temp-qualified names.
func normalizeSQLTableName(raw string) (string, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", false
	}
	parts := strings.Split(raw, ".")
	for i := range parts {
		parts[i] = strings.ToLower(strings.Trim(strings.TrimSpace(parts[i]), `"`))
	}
	if len(parts) == 2 && parts[0] == "pg_temp" {
		return "", false
	}
	name := parts[len(parts)-1]
	if name == "" {
		return "", false
	}
	return name, true
}

// extractParenBody returns the slice inside the leading balanced parentheses of s.
func extractParenBody(s string) (string, bool) {
	depth := 0
	for i := range len(s) {
		switch s[i] {
		case '(':
			depth++
		case ')':
			depth--
			if depth == 0 {
				return s[1:i], true
			}
		}
	}
	return "", false
}

// TestBackupService_CompleteRestoreResetsCachedS3Store verifies completeRestore
// clears the cached remote store and config pointers before returning.
func TestBackupService_CompleteRestoreResetsCachedS3Store(t *testing.T) {
	svc := &BackupService{
		settingRepo: &backupTestSettingStub{},
		now:         time.Now,
		log:         func(string, string, ...any) {},
		bgCtx:       context.Background(),
		s3Cfg:       &BackupS3Config{Bucket: "before-restore"},
	}
	svc.completeRestore(&BackupRecord{ID: "deadbeef", RestoreStatus: "running"})
	svc.storeMu.Lock()
	defer svc.storeMu.Unlock()
	require.Nil(t, svc.store)
	require.Nil(t, svc.s3Cfg)
}

func (backupTestSettingStub) GetValue(context.Context, string) (string, error) { return "", nil }
func (backupTestSettingStub) Set(context.Context, string, string) error        { return nil }

// matchesAnyBackupPattern reports whether table matches any pg_dump glob pattern in patterns.
func matchesAnyBackupPattern(patterns []string, table string) (bool, error) {
	for _, pattern := range patterns {
		matched, err := path.Match(pattern, table)
		if err != nil {
			return false, err
		}
		if matched {
			return true, nil
		}
	}
	return false, nil
}
