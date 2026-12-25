package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestVaultAESGCMRoundTrip(t *testing.T) {
	dir := t.TempDir()
	vm := NewVaultManager(dir, 15)

	if st := vm.Status(); st.Initialized || st.Unlocked {
		t.Fatalf("expected uninitialized vault: %+v", st)
	}
	if err := vm.Init("short"); err == nil {
		t.Fatal("expected short passphrase error")
	}
	if err := vm.Init("MySuperSecret#2026"); err != nil {
		t.Fatalf("Init: %v", err)
	}

	secretText := "CONFIDENTIAL_PASSPORT_NUMBER_998877"
	item, err := vm.StoreFile("passport.txt", "text/plain", strings.NewReader(secretText))
	if err != nil {
		t.Fatalf("StoreFile: %v", err)
	}

	// Verify on-disk blob is encrypted (does NOT contain plaintext)
	rawBlob, err := os.ReadFile(filepath.Join(dir, "vault", "blobs", item.ID+".enc"))
	if err != nil {
		t.Fatalf("ReadFile blob: %v", err)
	}
	if bytes.Contains(rawBlob, []byte("CONFIDENTIAL")) {
		t.Fatal("vault blob on disk contains plaintext!")
	}

	// Lock -> verify blocked -> wrong password fails -> right password unlocks & decrypts
	vm.Lock()
	if _, err := vm.ListFiles(); err != ErrVaultLocked {
		t.Fatalf("expected ErrVaultLocked, got %v", err)
	}
	if err := vm.Unlock("wrong-password"); err != ErrWrongPassword {
		t.Fatalf("expected ErrWrongPassword, got %v", err)
	}
	if err := vm.Unlock("MySuperSecret#2026"); err != nil {
		t.Fatalf("Unlock: %v", err)
	}
	gotItem, plain, err := vm.OpenFile(item.ID)
	if err != nil || gotItem.Name != "passport.txt" || string(plain) != secretText {
		t.Fatalf("OpenFile mismatch: item=%+v plain=%q err=%v", gotItem, string(plain), err)
	}
	if err := vm.DeleteFile(item.ID); err != nil {
		t.Fatalf("DeleteFile: %v", err)
	}
	files, _ := vm.ListFiles()
	if len(files) != 0 {
		t.Fatalf("expected empty vault after delete, got %d", len(files))
	}
}
