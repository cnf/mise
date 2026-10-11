package mesh

import (
	"archive/zip"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
)

const modelPart = "3D/3dmodel.model"

// maxModelXML caps the decompressed model part (zip-bomb guard).
const maxModelXML = 512 << 20

type xModel struct {
	Unit      string `xml:"unit,attr"`
	Resources struct {
		Objects []xObject `xml:"object"`
	} `xml:"resources"`
	Build struct {
		Items []xItem `xml:"item"`
	} `xml:"build"`
}

type xObject struct {
	ID   string `xml:"id,attr"`
	Mesh *struct {
		Vertices []struct {
			X float64 `xml:"x,attr"`
			Y float64 `xml:"y,attr"`
			Z float64 `xml:"z,attr"`
		} `xml:"vertices>vertex"`
		Triangles []struct {
			V1 int `xml:"v1,attr"`
			V2 int `xml:"v2,attr"`
			V3 int `xml:"v3,attr"`
		} `xml:"triangles>triangle"`
	} `xml:"mesh"`
	Components []struct {
		ObjectID  string `xml:"objectid,attr"`
		Transform string `xml:"transform,attr"`
	} `xml:"components>component"`
}

type xItem struct {
	ObjectID  string `xml:"objectid,attr"`
	Transform string `xml:"transform,attr"`
}

// m is a 3MF affine transform: 12 numbers, row-vector convention.
type m [12]float64

var ident = m{1, 0, 0, 0, 1, 0, 0, 0, 1, 0, 0, 0}

func parseM(s string) (m, error) {
	if strings.TrimSpace(s) == "" {
		return ident, nil
	}
	f := strings.Fields(s)
	if len(f) != 12 {
		return m{}, fmt.Errorf("bad transform %q", s)
	}
	var out m
	for i := range f {
		v, err := strconv.ParseFloat(f[i], 64)
		if err != nil {
			return m{}, err
		}
		out[i] = v
	}
	return out, nil
}

// mul returns a·b: apply a first, then b.
func mul(a, b m) m {
	var r m
	for row := 0; row < 3; row++ {
		for col := 0; col < 3; col++ {
			r[row*3+col] = a[row*3+0]*b[0*3+col] + a[row*3+1]*b[1*3+col] + a[row*3+2]*b[2*3+col]
		}
	}
	for col := 0; col < 3; col++ {
		r[9+col] = a[9]*b[col] + a[10]*b[3+col] + a[11]*b[6+col] + b[9+col]
	}
	return r
}

func unitScale(u string) float64 {
	switch u {
	case "micron":
		return 1e-6
	case "centimeter":
		return 1e-2
	case "meter":
		return 1
	case "inch":
		return 0.0254
	case "foot":
		return 0.3048
	}
	return 1e-3 // millimeter is the spec default
}

// IsThreeMF reports whether data is a zip holding a 3MF model part.
func IsThreeMF(data []byte) bool {
	zr, err := zip.NewReader(bytesReaderAt(data), int64(len(data)))
	if err != nil {
		return false
	}
	for _, f := range zr.File {
		if strings.EqualFold(f.Name, modelPart) {
			return true
		}
	}
	return false
}

type bytesReaderAt []byte

func (b bytesReaderAt) ReadAt(p []byte, off int64) (int, error) {
	if off >= int64(len(b)) {
		return 0, io.EOF
	}
	n := copy(p, b[off:])
	if n < len(p) {
		return n, io.EOF
	}
	return n, nil
}

// ThreeMFToGLB flattens the build of a 3MF (mesh objects, components and item
// transforms) into one GLB. Colours, materials and the production extension's
// external model files are not carried over.
func ThreeMFToGLB(data []byte) ([]byte, error) {
	zr, err := zip.NewReader(bytesReaderAt(data), int64(len(data)))
	if err != nil {
		return nil, err
	}
	var mdl xModel
	found := false
	for _, f := range zr.File {
		if !strings.EqualFold(f.Name, modelPart) {
			continue
		}
		rc, err := f.Open()
		if err != nil {
			return nil, err
		}
		err = xml.NewDecoder(io.LimitReader(rc, maxModelXML)).Decode(&mdl)
		rc.Close()
		if err != nil {
			return nil, fmt.Errorf("3MF model: %w", err)
		}
		found = true
	}
	if !found {
		return nil, errors.New("not a 3MF file")
	}
	objs := map[string]*xObject{}
	for i := range mdl.Resources.Objects {
		objs[mdl.Resources.Objects[i].ID] = &mdl.Resources.Objects[i]
	}
	scale := unitScale(mdl.Unit)

	var out tris
	var emit func(id string, tf m, depth int) error
	emit = func(id string, tf m, depth int) error {
		o := objs[id]
		if o == nil {
			return fmt.Errorf("3MF refers to missing object %q (external model files are not supported)", id)
		}
		if depth > 16 {
			return errors.New("3MF components nest too deeply")
		}
		if o.Mesh != nil {
			vs := o.Mesh.Vertices
			for _, tr := range o.Mesh.Triangles {
				for _, idx := range [3]int{tr.V1, tr.V2, tr.V3} {
					if idx < 0 || idx >= len(vs) {
						return errors.New("3MF triangle index out of range")
					}
					v := vs[idx]
					x := v.X*tf[0] + v.Y*tf[3] + v.Z*tf[6] + tf[9]
					y := v.X*tf[1] + v.Y*tf[4] + v.Z*tf[7] + tf[10]
					z := v.X*tf[2] + v.Y*tf[5] + v.Z*tf[8] + tf[11]
					out = appendVertex(out, x, y, z, scale)
				}
				if len(out)/9 > MaxTriangles {
					return fmt.Errorf("model exceeds %d triangles", MaxTriangles)
				}
			}
		}
		for _, c := range o.Components {
			ct, err := parseM(c.Transform)
			if err != nil {
				return err
			}
			if err := emit(c.ObjectID, mul(ct, tf), depth+1); err != nil {
				return err
			}
		}
		return nil
	}
	for _, it := range mdl.Build.Items {
		tf, err := parseM(it.Transform)
		if err != nil {
			return nil, err
		}
		if err := emit(it.ObjectID, tf, 0); err != nil {
			return nil, err
		}
	}
	return buildGLB(out)
}
