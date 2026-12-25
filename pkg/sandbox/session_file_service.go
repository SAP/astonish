package sandbox

// SessionFileService is trusted composition for the persistent session file
// service (shared /workspace storage), never compute. References encode
// storage identity, not authority.
type SessionFileService struct {
	Client                              *FileServiceClient
	SigningKey                          []byte
	StorageInstanceID, Audience, Volume string
	Backend                             BackendKind
}

// DecodeSessionFileLine decodes one file-service metadata line, surfacing a
// typed file error when the service reported one.
func DecodeSessionFileLine(line []byte, out any) error {
	return DecodeBotHomeFileLine(line, out)
}
