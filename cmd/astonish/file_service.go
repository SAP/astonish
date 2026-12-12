package astonish

import (
	"flag"
	"fmt"
	"net/http"
	"os"
	"time"

	"github.com/SAP/astonish/pkg/sandbox"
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
	owner := f.String("protected-owner", os.Getenv("ASTONISH_FILE_SERVICE_PROTECTED_OWNER"), "uid:gid owning protected storage (default 0:0; root-squashed NFS requires the export's anonymous identity)")
	if err := f.Parse(args); err != nil {
		return err
	}
	if f.NArg() != 0 {
		return fmt.Errorf("file-service accepts no commands or scripts")
	}
	key := []byte(os.Getenv("ASTONISH_FILE_SERVICE_KEY"))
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
