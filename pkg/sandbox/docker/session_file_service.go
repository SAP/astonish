package docker

import (
	"github.com/SAP/astonish/pkg/sandbox"
)

// SetFileService installs daemon-owned persistent session storage before
// accepting requests.
func (db *DockerBackend) SetFileService(client *sandbox.FileServiceClient, storageInstanceID, audience, volume string, signingKey []byte) {
	db.botStorage = &sandbox.SessionFileService{Client: client, StorageInstanceID: storageInstanceID, Audience: audience, Volume: volume, SigningKey: append([]byte(nil), signingKey...), Backend: sandbox.BackendKindDocker}
}
