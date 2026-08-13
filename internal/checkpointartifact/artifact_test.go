package checkpointartifact

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestDeterministicCheckpointRestoresOnDifferentNode(t *testing.T) {
	ctx := context.Background()
	remote := t.TempDir()
	workspace := filepath.Join(t.TempDir(), "workspace.ext4")
	contents := bytes.Repeat([]byte("ampule-workspace-block\x00"), 8192)
	if err := os.WriteFile(workspace, contents, 0o640); err != nil {
		t.Fatal(err)
	}
	nodeA, err := NewManager(FilesystemStore{Root: remote}, filepath.Join(t.TempDir(), "node-a-cache"))
	if err != nil {
		t.Fatal(err)
	}
	first, err := nodeA.CreateAndUpload(ctx, workspace)
	if err != nil {
		t.Fatal(err)
	}
	nodeACold, err := NewManager(FilesystemStore{Root: remote}, filepath.Join(t.TempDir(), "node-a-cold-cache"))
	if err != nil {
		t.Fatal(err)
	}
	second, err := nodeACold.CreateAndUpload(ctx, workspace)
	if err != nil {
		t.Fatal(err)
	}
	if first != second {
		t.Fatalf("deterministic results differ: %#v != %#v", first, second)
	}

	nodeB, err := NewManager(FilesystemStore{Root: remote}, filepath.Join(t.TempDir(), "node-b-cache"))
	if err != nil {
		t.Fatal(err)
	}
	destination := filepath.Join(t.TempDir(), "node-b", "workspace.ext4")
	if err := os.MkdirAll(filepath.Dir(destination), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(destination, []byte("stale node-local state"), 0o640); err != nil {
		t.Fatal(err)
	}
	if err := nodeB.Materialize(ctx, Restore{
		CheckpointID: "chk_test", ManifestDigest: first.ManifestDigest, ManifestKey: first.ManifestKey,
	}, destination); err != nil {
		t.Fatal(err)
	}
	restored, err := os.ReadFile(destination)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(restored, contents) {
		t.Fatal("different-node restore did not reproduce the workspace")
	}
}

func TestMaterializeRepairsCorruptImmutableCache(t *testing.T) {
	ctx := context.Background()
	remote := t.TempDir()
	workspace := filepath.Join(t.TempDir(), "workspace.ext4")
	if err := os.WriteFile(workspace, bytes.Repeat([]byte("data"), 4096), 0o640); err != nil {
		t.Fatal(err)
	}
	producer, _ := NewManager(FilesystemStore{Root: remote}, filepath.Join(t.TempDir(), "producer"))
	result, err := producer.CreateAndUpload(ctx, workspace)
	if err != nil {
		t.Fatal(err)
	}
	cache := filepath.Join(t.TempDir(), "consumer")
	consumer, _ := NewManager(FilesystemStore{Root: remote}, cache)
	restore := Restore{CheckpointID: "chk_test", ManifestDigest: result.ManifestDigest, ManifestKey: result.ManifestKey}
	destination := filepath.Join(t.TempDir(), "workspace.ext4")
	if err := consumer.Materialize(ctx, restore, destination); err != nil {
		t.Fatal(err)
	}
	manifestBytes, err := os.ReadFile(consumer.cachePath(result.ManifestKey))
	if err != nil {
		t.Fatal(err)
	}
	var manifest Manifest
	if err := json.Unmarshal(manifestBytes, &manifest); err != nil {
		t.Fatal(err)
	}
	corrupt := consumer.cachePath(manifest.Blob.Key)
	if err := os.Chmod(corrupt, 0o640); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(corrupt, []byte("corrupt"), 0o440); err != nil {
		t.Fatal(err)
	}
	if err := consumer.Materialize(ctx, restore, destination); err != nil {
		t.Fatalf("corrupt cache was not repaired from remote: %v", err)
	}
}

func TestMaterializeRejectsCorruptRemoteObject(t *testing.T) {
	ctx := context.Background()
	remote := t.TempDir()
	workspace := filepath.Join(t.TempDir(), "workspace.ext4")
	if err := os.WriteFile(workspace, bytes.Repeat([]byte("data"), 4096), 0o640); err != nil {
		t.Fatal(err)
	}
	producer, _ := NewManager(FilesystemStore{Root: remote}, filepath.Join(t.TempDir(), "producer"))
	result, err := producer.CreateAndUpload(ctx, workspace)
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := os.ReadFile(filepath.Join(remote, filepath.FromSlash(result.ManifestKey)))
	if err != nil {
		t.Fatal(err)
	}
	var manifest Manifest
	if err := json.Unmarshal(encoded, &manifest); err != nil {
		t.Fatal(err)
	}
	remoteBlob := filepath.Join(remote, filepath.FromSlash(manifest.Blob.Key))
	if err := os.Chmod(remoteBlob, 0o640); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(remoteBlob, []byte("corrupt"), 0o440); err != nil {
		t.Fatal(err)
	}
	consumer, _ := NewManager(FilesystemStore{Root: remote}, filepath.Join(t.TempDir(), "consumer"))
	err = consumer.Materialize(ctx, Restore{
		CheckpointID: "chk_test", ManifestDigest: result.ManifestDigest, ManifestKey: result.ManifestKey,
	}, filepath.Join(t.TempDir(), "workspace.ext4"))
	if err == nil {
		t.Fatal("corrupt remote workspace object was accepted")
	}
}

func TestMaterializeRequiresContentAddressedManifestKey(t *testing.T) {
	manager, err := NewManager(FilesystemStore{Root: t.TempDir()}, filepath.Join(t.TempDir(), "cache"))
	if err != nil {
		t.Fatal(err)
	}
	err = manager.Materialize(context.Background(), Restore{
		CheckpointID:   "chk_test",
		ManifestDigest: "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
		ManifestKey:    "workspace/manifests/sha256/bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb.json",
	}, filepath.Join(t.TempDir(), "workspace.ext4"))
	if err == nil {
		t.Fatal("restore descriptor with mismatched manifest key and digest was accepted")
	}
}

func TestLoadStaticCredentialsRequiresPair(t *testing.T) {
	directory := t.TempDir()
	if err := os.WriteFile(filepath.Join(directory, "checkpoint-access-key"), []byte("access\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := loadStaticCredentials(directory); err == nil {
		t.Fatal("incomplete static credential pair was accepted")
	}
	if err := os.WriteFile(filepath.Join(directory, "checkpoint-secret-key"), []byte("secret\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	access, secret, present, err := loadStaticCredentials(directory)
	if err != nil || !present || access != "access" || secret != "secret" {
		t.Fatalf("credentials = %q %q %t, err %v", access, secret, present, err)
	}
}
