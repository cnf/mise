package mesh

import (
	"archive/zip"
	"bytes"
	"encoding/binary"
	"fmt"
	"math"
	"testing"
)

func binSTL() []byte {
	var b bytes.Buffer
	b.Write(make([]byte, 80))
	binary.Write(&b, binary.LittleEndian, uint32(1))
	for _, f := range []float32{0, 0, 1, 0, 0, 0, 10, 0, 0, 0, 10, 0} {
		binary.Write(&b, binary.LittleEndian, f)
	}
	b.Write([]byte{0, 0})
	return b.Bytes()
}

func glbTri(t *testing.T, glb []byte) (count int) {
	t.Helper()
	if string(glb[:4]) != "glTF" || binary.LittleEndian.Uint32(glb[8:]) != uint32(len(glb)) {
		t.Fatal("bad GLB header")
	}
	jl := binary.LittleEndian.Uint32(glb[12:])
	var n int
	_, err := fmt.Sscanf(string(glb[20 : 20+jl][bytes.Index(glb[20:20+jl], []byte(`"count":`)):]), `"count":%d`, &n)
	if err != nil {
		t.Fatal(err)
	}
	return n / 3
}

func TestSTL(t *testing.T) {
	b := binSTL()
	if !IsBinarySTL(b) {
		t.Fatal("binary STL not recognised")
	}
	glb, err := STLToGLB(b)
	if err != nil || glbTri(t, glb) != 1 {
		t.Fatalf("binary: %v", err)
	}
	asc := []byte("solid x\nfacet normal 0 0 1\nouter loop\nvertex 0 0 0\nvertex 10 0 0\nvertex 0 10 0\nendloop\nendfacet\nendsolid")
	glb, err = STLToGLB(asc)
	if err != nil || glbTri(t, glb) != 1 {
		t.Fatalf("ascii: %v", err)
	}
	// mm -> m, Z-up -> Y-up: (0,10,0) becomes (0,0,-0.01)
	if !bytes.Contains(glb, []byte(`"min":[0,0,-0.01]`)) {
		t.Errorf("unexpected bounds: %s", glb[20:300])
	}
	for _, bad := range [][]byte{nil, []byte("hello"), b[:90]} {
		if _, err := STLToGLB(bad); err == nil {
			t.Errorf("%q should be rejected", bad)
		}
	}
	nan := binSTL()
	binary.LittleEndian.PutUint32(nan[96:], math.Float32bits(float32(math.NaN())))
	if _, err := STLToGLB(nan); err == nil {
		t.Error("NaN should be rejected")
	}
}

func TestThreeMF(t *testing.T) {
	model := `<?xml version="1.0"?><model unit="millimeter" xmlns="http://schemas.microsoft.com/3dmanufacturing/core/2015/02">
<resources>
<object id="1" type="model"><mesh><vertices>
<vertex x="0" y="0" z="0"/><vertex x="10" y="0" z="0"/><vertex x="0" y="10" z="0"/></vertices>
<triangles><triangle v1="0" v2="1" v3="2"/></triangles></mesh></object>
<object id="2"><components><component objectid="1" transform="1 0 0 0 1 0 0 0 1 5 0 0"/></components></object>
</resources>
<build><item objectid="2" transform="1 0 0 0 1 0 0 0 1 0 0 20"/></build></model>`
	var z bytes.Buffer
	zw := zip.NewWriter(&z)
	w, _ := zw.Create("3D/3dmodel.model")
	w.Write([]byte(model))
	zw.Close()
	if !IsThreeMF(z.Bytes()) {
		t.Fatal("3MF not recognised")
	}
	glb, err := ThreeMFToGLB(z.Bytes())
	if err != nil || glbTri(t, glb) != 1 {
		t.Fatalf("3mf: %v", err)
	}
	// x 0..10 +5 offset => max x 0.015 ; z 20 mm => glTF y 0.02
	if !bytes.Contains(glb, []byte(`"min":[0.005,0.02,-0.01]`)) {
		t.Errorf("transforms not applied: %s", glb[20:320])
	}
	if IsThreeMF([]byte("PK nonsense")) {
		t.Error("garbage taken for 3MF")
	}
}

// TestEdgeLines: a cube outlines its 12 edges (not the 12 face diagonals), and
// a flat fan of coplanar triangles outlines only its rim.
func TestEdgeLines(t *testing.T) {
	c := [8][3]float32{{0, 0, 0}, {1, 0, 0}, {1, 1, 0}, {0, 1, 0}, {0, 0, 1}, {1, 0, 1}, {1, 1, 1}, {0, 1, 1}}
	quads := [6][4]int{{0, 3, 2, 1}, {4, 5, 6, 7}, {0, 1, 5, 4}, {1, 2, 6, 5}, {2, 3, 7, 6}, {3, 0, 4, 7}}
	var cube tris
	for _, q := range quads {
		for _, i := range [6]int{0, 1, 2, 0, 2, 3} {
			cube = append(cube, c[q[i]][:]...)
		}
	}
	if got := len(featureEdges(cube)) / 6; got != 12 {
		t.Errorf("cube: %d edges, want 12", got)
	}
	var flat tris
	for _, i := range [6]int{0, 1, 2, 0, 2, 3} {
		flat = append(flat, c[i][0], c[i][1], 0)
	}
	if got := len(featureEdges(flat)) / 6; got != 4 {
		t.Errorf("flat square: %d edges, want 4 (the diagonal is not a feature)", got)
	}
	glb, err := buildGLB(cube)
	if err != nil || !bytes.Contains(glb, []byte(`"mode":1`)) {
		t.Errorf("cube GLB should carry a LINES primitive: %v", err)
	}
}
