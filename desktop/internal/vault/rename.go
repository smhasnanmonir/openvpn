package vault

import (
	"os"
	"time"
)

// renameWithRetry retries transient Windows rename failures caused by
// antivirus/indexer/OneDrive handles (D69).
func renameWithRetry(oldPath, newPath string) error {
	var err error
	for attempt := 0; attempt < 10; attempt++ {
		err = os.Rename(oldPath, newPath)
		if err == nil || !retryableRename(err) {
			return err
		}
		time.Sleep(75 * time.Millisecond)
	}
	return err
}
