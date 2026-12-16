package extract

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestResolveUnforgeBinFallsBackToCLIExecutable(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	requested := filepath.Join(dir, "unforge.exe")
	fallback := filepath.Join(dir, "unforge.cli.exe")
	if err := os.WriteFile(fallback, []byte("stub"), 0o664); err != nil {
		t.Fatalf("write unforge.cli.exe: %v", err)
	}

	resolved, err := resolveUnforgeBin(requested)
	if err != nil {
		t.Fatalf("resolve unforge bin: %v", err)
	}
	if resolved != fallback {
		t.Fatalf("expected fallback %s, got %s", fallback, resolved)
	}
}

func TestResolveScDataDumperBinRejectsMissingLocalRuntime(t *testing.T) {
	t.Parallel()

	hostBaseDir := t.TempDir()
	resolved, err := resolveScDataDumperBin(context.Background(), "php", hostBaseDir)
	if err == nil {
		t.Fatalf("expected local runtime error, got resolved=%s", resolved)
	}
	if !strings.Contains(err.Error(), "vendor/autoload.php") {
		t.Fatalf("expected vendor/autoload.php error, got: %v", err)
	}
}

func TestPrependPHPExtensionDirectiveAvoidsDuplicates(t *testing.T) {
	t.Parallel()

	args := []string{"-d", "memory_limit=2G", "cli.php", "load:data"}
	got := prependPHPExtensionDirective(args, "iconv")
	if len(got) != len(args)+2 {
		t.Fatalf("expected directive to be prepended once, got %v", got)
	}

	got = prependPHPExtensionDirective(got, "iconv")
	count := 0
	for i := 0; i < len(got)-1; i++ {
		if got[i] == "-d" && got[i+1] == "extension=iconv" {
			count++
		}
	}
	if count != 1 {
		t.Fatalf("expected exactly one iconv directive, got %d in %v", count, got)
	}
}

func TestValidateScDataDumperOutputsRejectsEmptyNewFormat(t *testing.T) {
	t.Parallel()

	rawDir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(rawDir, "Data"), 0o775); err != nil {
		t.Fatalf("mkdir data: %v", err)
	}
	if err := os.WriteFile(filepath.Join(rawDir, "Data", "Game2.dcb"), []byte("stub"), 0o664); err != nil {
		t.Fatalf("write Game2.dcb: %v", err)
	}

	for _, name := range []string{
		"items.json",
		"ships.json",
		"manufacturers.json",
		filepath.Join("", "classToPathMap-"+scDataDumperCachePlatform()+".json"),
		filepath.Join("", "entityMetadataMap-"+scDataDumperCachePlatform()+".json"),
		filepath.Join("", "uuidToPathMap-"+scDataDumperCachePlatform()+".json"),
	} {
		if err := os.WriteFile(filepath.Join(rawDir, name), []byte("[]\n"), 0o664); err != nil {
			t.Fatalf("write %s: %v", name, err)
		}
	}

	err := validateScDataDumperOutputs(rawDir)
	if err == nil {
		t.Fatal("expected error for empty scdatadumper outputs")
	}
	if !strings.Contains(err.Error(), "Data/Game2.dcb") {
		t.Fatalf("expected Game2.dcb hint, got: %v", err)
	}
}

func TestMirrorScDataDumperCacheFilesCopiesOnlyCacheArtifacts(t *testing.T) {
	t.Parallel()

	importDir := t.TempDir()
	rawDir := t.TempDir()

	cacheName := "classToPathMap-" + scDataDumperCachePlatform() + ".json"
	if err := os.WriteFile(filepath.Join(importDir, cacheName), []byte("{}\n"), 0o664); err != nil {
		t.Fatalf("write cache: %v", err)
	}
	if err := os.WriteFile(filepath.Join(importDir, "items.json"), []byte("[]\n"), 0o664); err != nil {
		t.Fatalf("write items: %v", err)
	}

	if err := mirrorScDataDumperCacheFiles(importDir, rawDir); err != nil {
		t.Fatalf("mirror cache files: %v", err)
	}

	if _, err := os.Stat(filepath.Join(rawDir, cacheName)); err != nil {
		t.Fatalf("expected mirrored cache file: %v", err)
	}
	if _, err := os.Stat(filepath.Join(rawDir, "items.json")); !os.IsNotExist(err) {
		t.Fatalf("expected items.json to be ignored, got err=%v", err)
	}
}
