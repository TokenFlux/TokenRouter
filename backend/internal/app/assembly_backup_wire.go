//go:build wireinject

package app

import (
	"github.com/google/wire"
)

// assembly_backup_wire.go registers backup administration constructors with
// Wire. Backup HTTP operations use the application backup service and its
// archive resources.

// backupAssemblyProviders supplies the backup service and its HTTP handler
// constructor.
var backupAssemblyProviders = wire.NewSet(
	provideBackup,
	provideBackupHTTP,
)
