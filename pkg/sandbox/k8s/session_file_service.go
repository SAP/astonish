package k8s

import (
	"github.com/SAP/astonish/pkg/sandbox"
)

// SetFileService installs daemon-owned persistent session storage before
// accepting requests.
func (b *K8sBackend) SetFileService(client *sandbox.FileServiceClient, storageInstanceID, audience, volume string, signingKey []byte) {
	b.botStorage = &sandbox.SessionFileService{Client: client, StorageInstanceID: storageInstanceID, Audience: audience, Volume: volume, SigningKey: append([]byte(nil), signingKey...), Backend: sandbox.BackendKindK8s}
}
