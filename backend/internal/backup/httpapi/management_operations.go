package httpapi

import (
	"github.com/TokenFlux/TokenRouter/internal/backup"
	"github.com/TokenFlux/TokenRouter/internal/server/adminapi"
)

// management_operations.go describes registered administrative HTTP operations for
// MCP discovery and permission selection. Request schemas reference the same input
// types decoded by handlers; metadata records query arguments, side effects, and
// browser confirmation requirements before the shared executor admits a call.

// ManagementOperations supplies stable permission identities and parameter descriptions
// for this module. Registrars mount these descriptions together with existing HTTP handlers.
var ManagementOperations = map[string]*adminapi.Operation{
	"backups.content_config.list": adminapi.Define(adminapi.Operation{
		Access:  adminapi.SuperOnly,
		ID:      "backups.content_config.list",
		TitleZH: "查看备份内容配置",
		Module:  "backups",
		Title:   "Get Content Config",
		Description: "GetContentConfig returns optional backup data selections and computed table exclusions from " +
			"the service. Missing or failed reads use disabled-group defaults; malformed saved JSON uses " +
			"shared error mapping before a response is written. This operation is available through " +
			"read_operation.",
		Method:      "GET",
		Path:        "/api/v1/admin/backups/content-config",
		ReadOnly:    true,
		Response:    "json",
		BrowserPath: "/admin/settings",
		Input:       adminapi.Arguments("/api/v1/admin/backups/content-config", []string{}, nil),
	}),
	"backups.content_config.update": adminapi.Define(adminapi.Operation{
		Access:  adminapi.SuperOnly,
		ID:      "backups.content_config.update",
		TitleZH: "修改备份内容配置",
		Module:  "backups",
		Title:   "Update Content Config",
		Description: "UpdateContentConfig binds the administrator's optional data-group selections and returns the " +
			"saved view with computed exclusions. Binding and service errors are mapped before success; " +
			"the service discards client exclusion lists and recomputes them from its group rules. " +
			"Omitted body fields follow the HTTP handler defaults; explicit null and empty collections " +
			"retain their documented meanings. Browser confirmation by the token owner is required.",
		Method:      "PUT",
		Path:        "/api/v1/admin/backups/content-config",
		Sensitive:   true,
		Response:    "json",
		BrowserPath: "/admin/settings",
		Input:       adminapi.Arguments("/api/v1/admin/backups/content-config", []string{}, (*backup.BackupContentConfig)(nil)),
	}),
	"backups.create": adminapi.Define(adminapi.Operation{
		Access:  adminapi.SuperOnly,
		ID:      "backups.create",
		TitleZH: "创建备份",
		Module:  "backups",
		Title:   "Create Backup",
		Description: "CreateBackup launches a tracked manual archive and returns its initial record with accepted " +
			"status. Binding errors are ignored, so the resulting ExpireDays pointer determines policy: " +
			"nil chooses fourteen days and supplied nonpositive values leave the archive without " +
			"expiration. Later operation results are queried by record ID. Omitted body fields follow the " +
			"HTTP handler defaults; explicit null and empty collections retain their documented meanings. " +
			"Browser confirmation by the token owner is required.",
		Method:      "POST",
		Path:        "/api/v1/admin/backups",
		Sensitive:   true,
		StepUp:      true,
		Response:    "json",
		BrowserPath: "/admin/settings",
		Input:       adminapi.Arguments("/api/v1/admin/backups", []string{}, (*CreateBackupRequest)(nil)),
	}),
	"backups.delete": adminapi.Define(adminapi.Operation{
		Access:  adminapi.SuperOnly,
		ID:      "backups.delete",
		TitleZH: "删除备份",
		Module:  "backups",
		Title:   "Delete Backup",
		Description: "DeleteBackup removes the selected record through service-managed object cleanup. A nonempty " +
			"ID is required here and canonical validation belongs to registered routes; service errors " +
			"are returned before the deleted=true success response is written. Browser confirmation by " +
			"the token owner is required.",
		Method:      "DELETE",
		Path:        "/api/v1/admin/backups/:id",
		Sensitive:   true,
		Response:    "json",
		BrowserPath: "/admin/settings",
		Input:       adminapi.Arguments("/api/v1/admin/backups/:id", []string{}, nil),
	}),
	"backups.download.list": adminapi.Define(adminapi.Operation{
		Access:  adminapi.SuperOnly,
		ID:      "backups.download.list",
		TitleZH: "下载备份",
		Module:  "backups",
		Title:   "Download Backup",
		Description: "DownloadBackup opens a completed single-file archive and streams its recorded byte length as " +
			"gzip content, closing the reader on return. Missing filenames use the ID plus sql.gz suffix, " +
			"and service validation errors are returned before streaming begins. This operation is " +
			"available through read_operation. Browser confirmation by the token owner is required.",
		Method:      "GET",
		Path:        "/api/v1/admin/backups/:id/download",
		ReadOnly:    true,
		Sensitive:   true,
		StepUp:      true,
		Response:    "file",
		BrowserPath: "/admin/settings",
		Input:       adminapi.Arguments("/api/v1/admin/backups/:id/download", []string{}, nil),
	}),
	"backups.download_url.list": adminapi.Define(adminapi.Operation{
		Access:  adminapi.SuperOnly,
		ID:      "backups.download_url.list",
		TitleZH: "获取备份下载链接",
		Module:  "backups",
		Title:   "Get Download URL",
		Description: "GetDownloadURL returns the application download path for matching single-file local " +
			"metadata, or delegates signed single/part URLs to the service. The local path response " +
			"itself does not check completion; opening that download and the service's signed-URL path " +
			"perform their respective completed-record checks. This operation is available through " +
			"read_operation. Browser confirmation by the token owner is required.",
		Method:      "GET",
		Path:        "/api/v1/admin/backups/:id/download-url",
		ReadOnly:    true,
		Sensitive:   true,
		StepUp:      true,
		Response:    "file",
		BrowserPath: "/admin/settings",
		Input:       adminapi.Arguments("/api/v1/admin/backups/:id/download-url", []string{}, nil),
	}),
	"backups.get": adminapi.Define(adminapi.Operation{
		Access:  adminapi.SuperOnly,
		ID:      "backups.get",
		TitleZH: "查看备份详情",
		Module:  "backups",
		Title:   "Get Backup",
		Description: "GetBackup returns one stored archive record for the nonempty route identifier. Registered " +
			"routes enforce canonical IDs before this handler; direct fixtures can call it with other " +
			"nonempty values and receive the service's lookup result. This operation is available through " +
			"read_operation.",
		Method:      "GET",
		Path:        "/api/v1/admin/backups/:id",
		ReadOnly:    true,
		Response:    "json",
		BrowserPath: "/admin/settings",
		Input:       adminapi.Arguments("/api/v1/admin/backups/:id", []string{}, nil),
	}),
	"backups.list": adminapi.Define(adminapi.Operation{
		Access:  adminapi.SuperOnly,
		ID:      "backups.list",
		TitleZH: "查看备份列表",
		Module:  "backups",
		Title:   "List Backups",
		Description: "ListBackups returns the service's ordered archive records under the items key. A nil record " +
			"list becomes an empty JSON array for clients; read errors are mapped instead of being " +
			"replaced by a successful empty result here. This operation is available through " +
			"read_operation.",
		Method:      "GET",
		Path:        "/api/v1/admin/backups",
		ReadOnly:    true,
		Response:    "json",
		BrowserPath: "/admin/settings",
		Input:       adminapi.Arguments("/api/v1/admin/backups", []string{}, nil),
	}),
	"backups.restore.create": adminapi.Define(adminapi.Operation{
		Access:  adminapi.SuperOnly,
		ID:      "backups.restore.create",
		TitleZH: "恢复数据库",
		Module:  "backups",
		Title:   "Restore Backup",
		Description: "RestoreBackup requires a bound password verifier, request password, and current " +
			"authentication subject before launching asynchronous restoration. The password is checked " +
			"exactly as supplied for that subject's ID; false returns bad request and verifier errors use " +
			"shared mapping. Successful registration returns accepted status with the service's running " +
			"restore record. Omitted body fields follow the HTTP handler defaults; explicit null and " +
			"empty collections retain their documented meanings. Browser confirmation by the token owner " +
			"is required.",
		Method:      "POST",
		Path:        "/api/v1/admin/backups/:id/restore",
		Sensitive:   true,
		StepUp:      true,
		Response:    "json",
		BrowserPath: "/admin/settings",
		Input:       adminapi.Arguments("/api/v1/admin/backups/:id/restore", []string{}, (*RestoreBackupRequest)(nil)),
	}),
	"backups.s3_config.list": adminapi.Define(adminapi.Operation{
		Access:  adminapi.SuperOnly,
		ID:      "backups.s3_config.list",
		TitleZH: "查看S3配置",
		Module:  "backups",
		Title:   "Get S3 Config",
		Description: "GetS3Config returns the secret-hidden remote configuration for legacy API clients. The " +
			"service handles missing or failed reads through compatible settings and defaults; a " +
			"malformed present legacy object reaches the shared HTTP error response path. This operation " +
			"is available through read_operation.",
		Method:      "GET",
		Path:        "/api/v1/admin/backups/s3-config",
		ReadOnly:    true,
		Response:    "json",
		BrowserPath: "/admin/settings",
		Input:       adminapi.Arguments("/api/v1/admin/backups/s3-config", []string{}, nil),
	}),
	"backups.s3_config.test.create": adminapi.Define(adminapi.Operation{
		Access:  adminapi.SuperOnly,
		ID:      "backups.s3_config.test.create",
		TitleZH: "测试S3连接",
		Module:  "backups",
		Title:   "Test S3 Connection",
		Description: "TestS3Connection probes candidate legacy S3 settings and returns ok plus a message inside a " +
			"successful envelope. Malformed binding returns bad request, while a failed bucket probe " +
			"remains a configuration result visible in response data. Omitted body fields follow the HTTP " +
			"handler defaults; explicit null and empty collections retain their documented meanings. " +
			"Browser confirmation by the token owner is required.",
		Method:      "POST",
		Path:        "/api/v1/admin/backups/s3-config/test",
		Sensitive:   true,
		StepUp:      true,
		Response:    "json",
		BrowserPath: "/admin/settings",
		Input:       adminapi.Arguments("/api/v1/admin/backups/s3-config/test", []string{}, (*backup.BackupS3Config)(nil)),
	}),
	"backups.s3_config.update": adminapi.Define(adminapi.Operation{
		Access:  adminapi.SuperOnly,
		ID:      "backups.s3_config.update",
		TitleZH: "修改S3配置",
		Module:  "backups",
		Title:   "Update S3 Config",
		Description: "UpdateS3Config binds legacy S3 settings and returns the service's saved view. The service " +
			"prepares secret reuse or encryption and invalidates its cached store; malformed JSON and " +
			"persistence errors are mapped before a response succeeds. Omitted body fields follow the " +
			"HTTP handler defaults; explicit null and empty collections retain their documented meanings. " +
			"Browser confirmation by the token owner is required.",
		Method:      "PUT",
		Path:        "/api/v1/admin/backups/s3-config",
		Sensitive:   true,
		StepUp:      true,
		Response:    "json",
		BrowserPath: "/admin/settings",
		Input:       adminapi.Arguments("/api/v1/admin/backups/s3-config", []string{}, (*backup.BackupS3Config)(nil)),
	}),
	"backups.schedule.list": adminapi.Define(adminapi.Operation{
		Access:  adminapi.SuperOnly,
		ID:      "backups.schedule.list",
		TitleZH: "查看备份计划",
		Module:  "backups",
		Title:   "Get Schedule",
		Description: "GetSchedule returns the service's saved cron and retention view. Its reader may supply " +
			"disabled defaults for missing or unusable settings; any returned service error uses shared " +
			"HTTP mapping before success. This operation is available through read_operation.",
		Method:      "GET",
		Path:        "/api/v1/admin/backups/schedule",
		ReadOnly:    true,
		Response:    "json",
		BrowserPath: "/admin/settings",
		Input:       adminapi.Arguments("/api/v1/admin/backups/schedule", []string{}, nil),
	}),
	"backups.schedule.update": adminapi.Define(adminapi.Operation{
		Access:  adminapi.SuperOnly,
		ID:      "backups.schedule.update",
		TitleZH: "修改备份计划",
		Module:  "backups",
		Title:   "Update Schedule",
		Description: "UpdateSchedule binds and persists cron and retention settings through the service. The " +
			"service requires an expression when enabled and validates every nonempty expression before " +
			"applying it; binding and application errors are returned before the updated JSON view " +
			"succeeds. Omitted body fields follow the HTTP handler defaults; explicit null and empty " +
			"collections retain their documented meanings. Browser confirmation by the token owner is " +
			"required.",
		Method:      "PUT",
		Path:        "/api/v1/admin/backups/schedule",
		Sensitive:   true,
		Response:    "json",
		BrowserPath: "/admin/settings",
		Input:       adminapi.Arguments("/api/v1/admin/backups/schedule", []string{}, (*backup.BackupScheduleConfig)(nil)),
	}),
	"backups.storage_config.list": adminapi.Define(adminapi.Operation{
		Access:  adminapi.SuperOnly,
		ID:      "backups.storage_config.list",
		TitleZH: "查看备份存储",
		Module:  "backups",
		Title:   "Get Storage Config",
		Description: "GetStorageConfig returns the service's administrator storage view with its effective local " +
			"path and hidden S3 secret. Configuration errors are translated through the shared response " +
			"helper before a successful JSON envelope is written. This operation is available through " +
			"read_operation.",
		Method:      "GET",
		Path:        "/api/v1/admin/backups/storage-config",
		ReadOnly:    true,
		Response:    "json",
		BrowserPath: "/admin/settings",
		Input:       adminapi.Arguments("/api/v1/admin/backups/storage-config", []string{}, nil),
	}),
	"backups.storage_config.test.create": adminapi.Define(adminapi.Operation{
		Access:  adminapi.SuperOnly,
		ID:      "backups.storage_config.test.create",
		TitleZH: "测试备份存储",
		Module:  "backups",
		Title:   "Test Storage Connection",
		Description: "TestStorageConnection binds a candidate destination and reports its access probe inside a " +
			"success envelope. Failed probes return ok=false and their message; malformed request JSON " +
			"still returns bad request before the probe runs. Omitted body fields follow the HTTP handler " +
			"defaults; explicit null and empty collections retain their documented meanings. Browser " +
			"confirmation by the token owner is required.",
		Method:      "POST",
		Path:        "/api/v1/admin/backups/storage-config/test",
		Sensitive:   true,
		StepUp:      true,
		Response:    "json",
		BrowserPath: "/admin/settings",
		Input:       adminapi.Arguments("/api/v1/admin/backups/storage-config/test", []string{}, (*backup.BackupStorageConfig)(nil)),
	}),
	"backups.storage_config.update": adminapi.Define(adminapi.Operation{
		Access:  adminapi.SuperOnly,
		ID:      "backups.storage_config.update",
		TitleZH: "修改备份存储",
		Module:  "backups",
		Title:   "Update Storage Config",
		Description: "UpdateStorageConfig binds and saves the unified destination through the backup service, " +
			"returning its secret-hidden view. Binding errors return bad request; destination " +
			"normalization, secret reuse, encryption, and cached-store reset belong to the service. " +
			"Omitted body fields follow the HTTP handler defaults; explicit null and empty collections " +
			"retain their documented meanings. Browser confirmation by the token owner is required.",
		Method:      "PUT",
		Path:        "/api/v1/admin/backups/storage-config",
		Sensitive:   true,
		StepUp:      true,
		Response:    "json",
		BrowserPath: "/admin/settings",
		Input:       adminapi.Arguments("/api/v1/admin/backups/storage-config", []string{}, (*backup.BackupStorageConfig)(nil)),
	}),
}
