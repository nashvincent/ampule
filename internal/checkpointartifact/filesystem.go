package checkpointartifact

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// FilesystemStore is useful for local development and tests. Its on-disk
// layout is identical to the object keys used by S3Store.
type FilesystemStore struct {
	Root string
}

func (s FilesystemStore) Put(ctx context.Context, key string, body io.Reader, size int64, digest string) error {
	if err := ValidateObjectKey(key); err != nil {
		return err
	}
	destination := filepath.Join(s.Root, filepath.FromSlash(key))
	if err := os.MkdirAll(filepath.Dir(destination), 0o750); err != nil {
		return err
	}
	if info, err := os.Stat(destination); err == nil {
		if info.Size() != size {
			return fmt.Errorf("existing checkpoint object has unexpected size")
		}
		return verifyFile(destination, digest, size)
	} else if !os.IsNotExist(err) {
		return err
	}
	temporary, err := os.CreateTemp(filepath.Dir(destination), ".upload-*")
	if err != nil {
		return err
	}
	temporaryPath := temporary.Name()
	defer os.Remove(temporaryPath)
	hasher := sha256.New()
	written, copyErr := io.Copy(io.MultiWriter(temporary, hasher), &contextReader{ctx: ctx, reader: body})
	if copyErr != nil {
		temporary.Close()
		return copyErr
	}
	if written != size || digestFromHash(hasher.Sum(nil)) != digest {
		temporary.Close()
		return fmt.Errorf("checkpoint object content does not match its descriptor")
	}
	if err := temporary.Sync(); err != nil {
		temporary.Close()
		return err
	}
	if err := temporary.Close(); err != nil {
		return err
	}
	if err := os.Chmod(temporaryPath, 0o440); err != nil {
		return err
	}
	if err := os.Rename(temporaryPath, destination); err != nil {
		if existingErr := verifyFile(destination, digest, size); existingErr == nil {
			return nil
		}
		return err
	}
	return syncDirectory(filepath.Dir(destination))
}

func (s FilesystemStore) Get(_ context.Context, key string) (io.ReadCloser, error) {
	if err := ValidateObjectKey(key); err != nil {
		return nil, err
	}
	return os.Open(filepath.Join(s.Root, filepath.FromSlash(key)))
}

func digestFromHash(sum []byte) string {
	return "sha256:" + hex.EncodeToString(sum)
}

func verifyFile(name, digest string, size int64) error {
	file, err := os.Open(name)
	if err != nil {
		return err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return err
	}
	if info.Size() != size {
		return fmt.Errorf("checkpoint object size mismatch")
	}
	hasher := sha256.New()
	if _, err := io.Copy(hasher, file); err != nil {
		return err
	}
	if !strings.EqualFold(digestFromHash(hasher.Sum(nil)), digest) {
		return fmt.Errorf("checkpoint object digest mismatch")
	}
	return nil
}

type contextReader struct {
	ctx    context.Context
	reader io.Reader
}

func (r *contextReader) Read(value []byte) (int, error) {
	select {
	case <-r.ctx.Done():
		return 0, r.ctx.Err()
	default:
		return r.reader.Read(value)
	}
}

func syncDirectory(directory string) error {
	file, err := os.Open(directory)
	if err != nil {
		return err
	}
	defer file.Close()
	return file.Sync()
}
