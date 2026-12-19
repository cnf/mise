// Package mesh turns STL and 3MF files into a glTF binary so the manual's
// vendored <model-viewer> can show them. The original file is what gets stored
// and downloaded; the GLB is derived on read, never stored.
package mesh

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"math"
)

// MaxTriangles bounds the work and the output (36 bytes per triangle).
const MaxTriangles = 3_000_000

// tris is an unindexed triangle soup: 9 floats per triangle, in metres, Y-up.
type tris []float32

// IsBinarySTL reports whether data is laid out as a binary STL: an 80-byte
// header, a uint32 count, then exactly count 50-byte facets. A file that starts
// with "solid" can still be binary, so the size check comes first.
func IsBinarySTL(data []byte) bool {
	if len(data) < 84 {
		return false
	}
	n := binary.LittleEndian.Uint32(data[80:84])
	return uint64(len(data)) == 84+50*uint64(n) && n > 0
}

// IsASCIISTL is a cheap content check for the text form.
func IsASCIISTL(data []byte) bool {
	head := data
	if len(head) > 1024 {
		head = head[:1024]
	}
	head = bytes.TrimLeft(head, " \t\r\n\xef\xbb\xbf")
	if !bytes.HasPrefix(head, []byte("solid")) {
		return false
	}
	return bytes.Contains(data, []byte("facet")) && bytes.Contains(data, []byte("vertex"))
}

// STLToGLB converts a binary or ASCII STL (millimetres, Z-up) to a GLB.
func STLToGLB(data []byte) ([]byte, error) {
	var t tris
	var err error
	if IsBinarySTL(data) {
		t, err = parseBinarySTL(data)
	} else if IsASCIISTL(data) {
		t, err = parseASCIISTL(data)
	} else {
		err = errors.New("not an STL file")
	}
	if err != nil {
		return nil, err
	}
	return buildGLB(t)
}

func parseBinarySTL(data []byte) (tris, error) {
	n := int(binary.LittleEndian.Uint32(data[80:84]))
	if n > MaxTriangles {
		return nil, fmt.Errorf("model has %d triangles, limit is %d", n, MaxTriangles)
	}
	t := make(tris, 0, n*9)
	for i := 0; i < n; i++ {
		f := data[84+50*i+12:] // skip the 12-byte normal
		for v := 0; v < 3; v++ {
			x := math.Float32frombits(binary.LittleEndian.Uint32(f[v*12:]))
			y := math.Float32frombits(binary.LittleEndian.Uint32(f[v*12+4:]))
			z := math.Float32frombits(binary.LittleEndian.Uint32(f[v*12+8:]))
			t = appendVertex(t, float64(x), float64(y), float64(z), 0.001)
		}
	}
	return t, nil
}

func parseASCIISTL(data []byte) (tris, error) {
	var t tris
	fields := bytes.Fields(data)
	for i := 0; i < len(fields); i++ {
		if string(fields[i]) != "vertex" {
			continue
		}
		if i+3 >= len(fields) {
			return nil, errors.New("truncated STL vertex")
		}
		var c [3]float64
		for k := 0; k < 3; k++ {
			if _, err := fmt.Sscanf(string(fields[i+1+k]), "%g", &c[k]); err != nil {
				return nil, fmt.Errorf("bad STL number %q", fields[i+1+k])
			}
		}
		t = appendVertex(t, c[0], c[1], c[2], 0.001)
		if len(t)/9 > MaxTriangles {
			return nil, fmt.Errorf("model exceeds %d triangles", MaxTriangles)
		}
		i += 3
	}
	if len(t) == 0 || len(t)%9 != 0 {
		return nil, errors.New("STL has no complete triangles")
	}
	return t, nil
}

// appendVertex scales to metres and rotates CAD Z-up to glTF Y-up.
func appendVertex(t tris, x, y, z, scale float64) tris {
	return append(t, float32(x*scale), float32(z*scale), float32(-y*scale))
}

// buildGLB packs a triangle soup into a one-mesh GLB with a neutral material.
func buildGLB(t tris) ([]byte, error) {
	if len(t) == 0 {
		return nil, errors.New("model has no triangles")
	}
	mn := [3]float32{math.MaxFloat32, math.MaxFloat32, math.MaxFloat32}
	mx := [3]float32{-math.MaxFloat32, -math.MaxFloat32, -math.MaxFloat32}
	for i := 0; i < len(t); i += 3 {
		for k := 0; k < 3; k++ {
			v := t[i+k]
			if v != v || math.IsInf(float64(v), 0) {
				return nil, errors.New("model contains a non-finite coordinate")
			}
			mn[k] = min(mn[k], v)
			mx[k] = max(mx[k], v)
		}
	}
	lines := featureEdges(t)
	bin := make([]byte, 4*(len(t)+len(lines)))
	for i, v := range append(append(tris{}, t...), lines...) {
		binary.LittleEndian.PutUint32(bin[4*i:], math.Float32bits(v))
	}
	// Surface: triangles. Outline: feature edges as a LINES primitive in a dark
	// material, drawn like the thin edge lines on a slicer preview.
	prims := []any{map[string]any{"attributes": map[string]any{"POSITION": 0}, "material": 0}}
	accessors := []any{map[string]any{
		"bufferView": 0, "componentType": 5126, "count": len(t) / 3,
		"type": "VEC3", "min": mn, "max": mx,
	}}
	views := []any{map[string]any{"buffer": 0, "byteOffset": 0, "byteLength": 4 * len(t), "target": 34962}}
	materials := []any{map[string]any{
		"doubleSided": true,
		"pbrMetallicRoughness": map[string]any{
			"baseColorFactor": []float64{1.0, 0.14, 0.0, 1},
			"metallicFactor":  0.0, "roughnessFactor": 0.45,
		},
	}}
	if len(lines) > 0 {
		prims = append(prims, map[string]any{"attributes": map[string]any{"POSITION": 1}, "material": 1, "mode": 1})
		accessors = append(accessors, map[string]any{
			"bufferView": 1, "componentType": 5126, "count": len(lines) / 3,
			"type": "VEC3", "min": mn, "max": mx,
		})
		views = append(views, map[string]any{"buffer": 0, "byteOffset": 4 * len(t), "byteLength": 4 * len(lines), "target": 34962})
		materials = append(materials, map[string]any{
			"pbrMetallicRoughness": map[string]any{
				"baseColorFactor": []float64{0.04, 0.04, 0.05, 1},
				"metallicFactor":  0.0, "roughnessFactor": 1.0,
			},
		})
	}
	doc := map[string]any{
		"asset":       map[string]any{"version": "2.0", "generator": "mise"},
		"scene":       0,
		"scenes":      []any{map[string]any{"nodes": []int{0}}},
		"nodes":       []any{map[string]any{"mesh": 0}},
		"meshes":      []any{map[string]any{"primitives": prims}},
		"materials":   materials,
		"accessors":   accessors,
		"bufferViews": views,
		"buffers":     []any{map[string]any{"byteLength": 4 * (len(t) + len(lines))}},
	}
	js, err := json.Marshal(doc)
	if err != nil {
		return nil, err
	}
	for len(js)%4 != 0 {
		js = append(js, ' ')
	}
	for len(bin)%4 != 0 {
		bin = append(bin, 0)
	}
	var b bytes.Buffer
	w := func(v uint32) { _ = binary.Write(&b, binary.LittleEndian, v) }
	b.WriteString("glTF")
	w(2)
	w(uint32(12 + 8 + len(js) + 8 + len(bin)))
	w(uint32(len(js)))
	b.WriteString("JSON")
	b.Write(js)
	w(uint32(len(bin)))
	b.WriteString("BIN\x00")
	b.Write(bin)
	return b.Bytes(), nil
}

// edgeAngleCos is the sharpest fold still drawn smooth: faces whose normals
// differ by more than 30 degrees get an outline, so curved surfaces stay clean
// while corners, steps and hole rims are traced.
const edgeAngleCos = 0.866

type edgeInfo struct {
	a, b  [3]float32
	n     [3]float64
	faces int
	sharp bool
}

// featureEdges returns line-list vertices (two per edge) for open boundary
// edges, non-manifold edges and creases sharper than 30 degrees. Vertices are
// welded by position (1 micrometre) because an STL stores each triangle alone.
func featureEdges(t tris) tris {
	type key [3]int32
	q := func(i int) key {
		return key{int32(math.Round(float64(t[i]) * 1e6)), int32(math.Round(float64(t[i+1]) * 1e6)), int32(math.Round(float64(t[i+2]) * 1e6))}
	}
	ids := map[key]uint32{}
	id := func(k key) uint32 {
		v, ok := ids[k]
		if !ok {
			v = uint32(len(ids))
			ids[k] = v
		}
		return v
	}
	edges := map[uint64]*edgeInfo{}
	var order []uint64
	for f := 0; f+9 <= len(t); f += 9 {
		var p [3][3]float64
		for k := 0; k < 3; k++ {
			for c := 0; c < 3; c++ {
				p[k][c] = float64(t[f+3*k+c])
			}
		}
		u := [3]float64{p[1][0] - p[0][0], p[1][1] - p[0][1], p[1][2] - p[0][2]}
		v := [3]float64{p[2][0] - p[0][0], p[2][1] - p[0][1], p[2][2] - p[0][2]}
		n := [3]float64{u[1]*v[2] - u[2]*v[1], u[2]*v[0] - u[0]*v[2], u[0]*v[1] - u[1]*v[0]}
		l := math.Sqrt(n[0]*n[0] + n[1]*n[1] + n[2]*n[2])
		if l == 0 {
			continue // degenerate sliver: contributes no edges
		}
		n = [3]float64{n[0] / l, n[1] / l, n[2] / l}
		var vid [3]uint32
		for k := 0; k < 3; k++ {
			vid[k] = id(q(f + 3*k))
		}
		for k := 0; k < 3; k++ {
			a, b := vid[k], vid[(k+1)%3]
			if a == b {
				continue
			}
			ek := uint64(min(a, b))<<32 | uint64(max(a, b))
			e := edges[ek]
			if e == nil {
				e = &edgeInfo{n: n}
				for c := 0; c < 3; c++ {
					e.a[c] = t[f+3*k+c]
					e.b[c] = t[f+3*((k+1)%3)+c]
				}
				edges[ek] = e
				order = append(order, ek)
			}
			e.faces++
			if e.faces == 2 && e.n[0]*n[0]+e.n[1]*n[1]+e.n[2]*n[2] < edgeAngleCos {
				e.sharp = true
			}
		}
	}
	var out tris
	for _, ek := range order {
		e := edges[ek]
		if e.faces != 2 || e.sharp {
			out = append(out, e.a[0], e.a[1], e.a[2], e.b[0], e.b[1], e.b[2])
		}
	}
	return out
}
