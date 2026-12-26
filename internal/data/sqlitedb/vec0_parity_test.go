package sqlitedb

import (
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"math"
	"testing"
)

func TestIntegrationVec0MetadataFilterKnn(t *testing.T) {
	// Arrange
	svc := newTestService(t, testSpec(), matrixAuthorizer{})
	ctx := adminCtx()
	mustExec(t, svc, ctx, "main",
		`CREATE VIRTUAL TABLE vec_items USING vec0(embedding float[3], category TEXT metadata)`, "")
	mustExec(t, svc, ctx, "main",
		`INSERT INTO vec_items(rowid, embedding, category) VALUES
		 (1, '[1,0,0]', 'a'),
		 (2, '[0,1,0]', 'b'),
		 (3, '[0.9,0.1,0]', 'a')`, "")

	// Act: KNN constrained by a metadata filter on category = 'a'
	knn := mustQuery(t, svc, ctx, "main",
		`SELECT rowid, distance FROM vec_items WHERE embedding MATCH ? AND category = 'a' ORDER BY distance LIMIT 2`,
		`["[1,0,0]"]`, 0)

	// Assert: only rows in category 'a' are returned, nearest first
	if knn.GetRowCount() != 2 {
		t.Fatalf("KNN rows = %v, want 2 rows for category 'a'", knn.GetRowsJson())
	}
	first := parseRow(t, knn.GetRowsJson()[0])
	second := parseRow(t, knn.GetRowsJson()[1])
	if first[0].(json.Number).String() != "1" {
		t.Fatalf("KNN first rowid = %v, want 1", first[0])
	}
	if second[0].(json.Number).String() != "3" {
		t.Fatalf("KNN second rowid = %v, want 3", second[0])
	}
	if d, err := first[1].(json.Number).Float64(); err != nil || d > 1e-6 {
		t.Fatalf("KNN first distance = %v, want ~0", first[1])
	}
}

func TestIntegrationVec0FullScanWithoutMatch(t *testing.T) {
	// Arrange
	svc := newTestService(t, testSpec(), matrixAuthorizer{})
	ctx := adminCtx()
	mustExec(t, svc, ctx, "main",
		`CREATE VIRTUAL TABLE vec_scans USING vec0(embedding float[2], tag TEXT metadata)`, "")
	mustExec(t, svc, ctx, "main",
		`INSERT INTO vec_scans(rowid, embedding, tag) VALUES
		 (10, '[1,0]', 'x'),
		 (20, '[0,1]', 'y')`, "")

	// Act: full scan without MATCH must read every row back with metadata
	scan := mustQuery(t, svc, ctx, "main",
		`SELECT rowid, tag, embedding FROM vec_scans ORDER BY rowid`, "", 0)

	// Assert
	if scan.GetRowCount() != 2 {
		t.Fatalf("full scan rows = %v, want 2", scan.GetRowsJson())
	}
	first := parseRow(t, scan.GetRowsJson()[0])
	second := parseRow(t, scan.GetRowsJson()[1])
	if first[0].(json.Number).String() != "10" || first[1] != "x" {
		t.Fatalf("full scan first row = %#v, want rowid 10 tag x", first)
	}
	if second[0].(json.Number).String() != "20" || second[1] != "y" {
		t.Fatalf("full scan second row = %#v, want rowid 20 tag y", second)
	}
	blob, ok := first[2].(map[string]any)
	if !ok {
		t.Fatalf("full scan embedding column = %#v, want base64 blob", first[2])
	}
	enc, ok := blob["$base64"].(string)
	if !ok {
		t.Fatalf("full scan embedding column = %#v, want $base64 encoding", first[2])
	}
	raw, err := base64.StdEncoding.DecodeString(enc)
	if err != nil {
		t.Fatalf("full scan embedding base64 = %q: %v", enc, err)
	}
	if len(raw) != 2*4 {
		t.Fatalf("full scan embedding length = %d bytes, want 8", len(raw))
	}
	for i, want := range []float32{1, 0} {
		if got := math.Float32frombits(binary.LittleEndian.Uint32(raw[i*4:])); got != want {
			t.Fatalf("full scan embedding[%d] = %v, want %v", i, got, want)
		}
	}
}

func TestIntegrationVec0DistanceFunctions(t *testing.T) {
	// Arrange
	svc := newTestService(t, testSpec(), matrixAuthorizer{})
	ctx := adminCtx()

	// Act: scalar distance functions usable outside virtual tables
	l2 := mustQuery(t, svc, ctx, "main", `SELECT vec_distance_l2('[1,0,0]', '[0,0,0]')`, "", 0)
	cos := mustQuery(t, svc, ctx, "main", `SELECT vec_distance_cosine('[1,0]', '[1,0]')`, "", 0)

	// Assert
	d, err := parseRow(t, l2.GetRowsJson()[0])[0].(json.Number).Float64()
	if err != nil {
		t.Fatalf("vec_distance_l2 result = %v", err)
	}
	if diff := d - 1.0; diff < -1e-6 || diff > 1e-6 {
		t.Fatalf("vec_distance_l2([1,0,0],[0,0,0]) = %v, want 1", d)
	}
	c, err := parseRow(t, cos.GetRowsJson()[0])[0].(json.Number).Float64()
	if err != nil {
		t.Fatalf("vec_distance_cosine result = %v", err)
	}
	if c < -1e-6 || c > 1e-6 {
		t.Fatalf("vec_distance_cosine([1,0],[1,0]) = %v, want 0", c)
	}
}
