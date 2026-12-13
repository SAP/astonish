package astonish

import (
	"errors"
	"flag"
	"fmt"
	"net/http"
	"os"
	"time"

	"github.com/SAP/astonish/pkg/sandbox"
	"github.com/SAP/astonish/pkg/secretenv"
)

// The isolated storage process initializes no model providers, daemon or compute.
func handleFileServiceCommand(args []string) error {
	f := flag.NewFlagSet("file-service", flag.ContinueOnError)
	root := f.String("root", "/files", "existing shared volume mount")
	listen := f.String("listen", "127.0.0.1:9394", "internal listening address")
	instance := f.String("storage-instance", "", "immutable deployment storage identity")
	audience := f.String("audience", "", "internal capability audience")
	cert := f.String("tls-cert", "", "TLS certificate reference")
	tlsKey := f.String("tls-key", "", "TLS private key reference")
	keyFile := f.String("signing-key-file", "", "read-only file holding the signing key (preferred over the ASTONISH_FILE_SERVICE_KEY environment variable)")
	owner := f.String("protected-owner", os.Getenv("ASTONISH_FILE_SERVICE_PROTECTED_OWNER"), "uid:gid owning protected storage (default 0:0; root-squashed NFS requires the export's anonymous identity)")
	if err := f.Parse(args); err != nil {
		return err
	}
	if f.NArg() != 0 {
		return fmt.Errorf("file-service accepts no commands or scripts")
	}
	key, err := loadFileServiceKey(*keyFile)
	if err != nil {
		return err
	}
	service, err := sandbox.NewFileService(sandbox.FileServiceConfig{Root: *root, Audience: *audience, StorageInstanceID: *instance, SigningKey: key, ProtectedOwner: *owner})
	if err != nil {
		return err
	}
	defer service.Close()
	server := &http.Server{Addr: *listen, Handler: service, ReadHeaderTimeout: 10 * time.Second, MaxHeaderBytes: 16 << 10}
	if (*cert == "") != (*tlsKey == "") {
		return fmt.Errorf("file-service TLS requires both certificate and key")
	}
	if *cert != "" {
		return server.ListenAndServeTLS(*cert, *tlsKey)
	}
	return server.ListenAndServe()
}

// loadFileServiceKey prefers a mounted key file. The legacy environment
// variable is still accepted but is removed from the process environment
// immediately so nothing the service spawns can inherit it.
func loadFileServiceKey(path string) ([]byte, error) {
	envKey := secretenv.Consume(secretenv.FileServiceKey)
	if path == "" {
		return []byte(envKey), nil
	}
	if envKey != "" {
		return nil, errors.New("file-service requires exactly one signing key source")
	}
	raw, err := os.ReadFile(path) // #nosec G304 -- operator-supplied secret mount
	if err != nil {
		return nil, errors.New("read file-service signing key failed")
	}
	// Byte-identical to the daemon's signing_key_file read: no trimming.
	return raw, nil
}
