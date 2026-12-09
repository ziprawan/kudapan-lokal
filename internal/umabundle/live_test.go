package umabundle_test

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"testing"

	_ "modernc.org/sqlite"

	"kudapan_lokal/internal/umabundle"
	"kudapan_lokal/internal/unityfs"
)

func TestLiveDownloadDecryptAndParseUmaBundle(t *testing.T) {
	if os.Getenv("UMA_LIVE_TEST") != "1" {
		t.Skip("set UMA_LIVE_TEST=1 to run live CDN UnityFS bundle test")
	}

	dbPath := filepath.Join("..", "..", "data", "manifest.db")
	if _, err := os.Stat(dbPath); err != nil {
		t.Skipf("local manifest.db not found at %q: %v", dbPath, err)
	}

	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("open manifest.db: %v", err)
	}
	defer db.Close()

	var assetName string
	err = db.QueryRow(`
		SELECT name FROM manifest_entries
		WHERE manifest_type IN ('announce', 'story', 'atlas', 'item')
		  AND length_windows > 512 AND length_windows < 262144
		  AND encryption_key_windows IS NOT NULL AND encryption_key_windows != 0
		ORDER BY length_windows ASC
		LIMIT 1`).Scan(&assetName)
	if err != nil {
		t.Fatalf("select small encrypted Windows bundle: %v", err)
	}

	loader := umabundle.NewLoader(
		umabundle.WithBundleDir(t.TempDir()),
		umabundle.WithManifestDBPath(dbPath),
	)

	bundle, asset, err := loader.LoadBundle(context.Background(), assetName)
	if err != nil {
		t.Fatalf("LoadBundle(%q): %v", assetName, err)
	}
	t.Logf("Parsed live bundle %q (hash=%s, version=%s, files=%d, serialized=%d, objects=%d)",
		asset.Name, asset.HashName, bundle.Header.UnityRevision,
		len(bundle.Files), len(bundle.SerializedFiles()), len(bundle.Objects()))

	if len(bundle.SerializedFiles()) == 0 {
		t.Fatalf("expected at least 1 SerializedFile in %q", assetName)
	}
	for _, sf := range bundle.SerializedFiles() {
		if ab, err := sf.AssetBundle(); err != nil {
			t.Errorf("ParseAssetBundle(%q): %v", sf.Name, err)
		} else if ab != nil {
			t.Logf("  AssetBundle %q container entries: %d", ab.Name, len(ab.Container))
		}
		for _, obj := range sf.Objects {
			if obj.TypeTree() != nil {
				if _, err := obj.ReadTypeTree(); err != nil {
					t.Errorf("ReadTypeTree(pathID=%d class=%s): %v", obj.PathID, obj.ClassID, err)
				}
			} else if obj.ClassID == unityfs.ClassIDMonoBehaviour {
				if _, err := unityfs.ParseMonoBehaviourHeader(obj); err != nil {
					t.Errorf("ParseMonoBehaviourHeader(pathID=%d): %v", obj.PathID, err)
				}
			}
		}
	}
}
