//go:build !linux

package sandbox

import (
	"io"
	"os"
)

type fileServiceRoots struct{}

func (*fileServiceRoots) Close()                   {}
func openFileServiceRoot(string) (*os.File, error) { return nil, ErrBotHomeUnsupported }
func openFileServiceRoots(*os.File, FileServiceGrant, bool) (*fileServiceRoots, error) {
	return nil, ErrBotHomeUnsupported
}
func (*fileServiceRoots) begin(FileServiceGrant) error { return ErrBotHomeUnsupported }
func (*fileServiceRoots) receipt(string) (FileServiceReceipt, error) {
	return FileServiceReceipt{}, ErrBotHomeUnsupported
}
func (*fileServiceRoots) save(FileServiceReceipt) error          { return ErrBotHomeUnsupported }
func stageInventory(*os.File, FileServiceGrant, io.Writer) error { return ErrBotHomeUnsupported }
func runFileServiceEngine(FileServiceGrant, *fileServiceRoots, io.Reader, io.Writer) error {
	return ErrBotHomeUnsupported
}
