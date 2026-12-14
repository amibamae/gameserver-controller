package workflow

import (
	"context"
	"errors"

	"github.com/amibamae/gameserver-controller/internal/protocolstate"
	"github.com/amibamae/gameserver-controller/internal/store"
)

// destructionBackup resolves the verified backup and also requires it to
// follow the server's last start. Planning and every step up to the provider
// destroy call use it. Later steps only confirm a destruction that has
// already happened, so refusing them would protect nothing and would leave
// the operation and its VM slot stuck.
func (w *ServerDestroyWorkflow) destructionBackup(ctx context.Context, server store.LogicalServer, parameters serverDestroyParameters) (VerifiedServerBackup, error) {
	backup, err := w.verifiedBackup(ctx, server, parameters)
	if err != nil {
		return VerifiedServerBackup{}, err
	}
	if err := backupFollowsLastStart(server.LifecycleEvents, backup.BackupID); err != nil {
		return VerifiedServerBackup{}, err
	}
	return backup, nil
}

// backupFollowsLastStart requires the server's history to record the backup's
// capture and no start after it. An equal generation does not prove this on
// its own: the controller released with Protocol 1.0.0 kept the generation on
// server.start, so a server it restarted can still carry the generation of an
// older backup.
func backupFollowsLastStart(events []store.LogicalServerStateEvent, backupID string) error {
	captured := false
	for _, event := range events {
		switch {
		case event.OperationID == backupID && event.ToState == protocolstate.ServerBackingUp:
			captured = true
		case captured && event.ToState == protocolstate.ServerStarting:
			return errors.New("the server was started after the verified backup was captured; server.destroy needs an offline backup from after the last start")
		}
	}
	if !captured {
		return errors.New("the server's lifecycle history does not record the capture of the verified backup")
	}
	return nil
}
