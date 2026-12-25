package store

import (
	"bytes"
	"encoding/gob"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"

	"daybook/sample"
)

// Tier-0 records are gob, which decodes several times faster than JSON. Gob drops zero values and flattens pointers,
// so a pointer to zero (GPU.PState = P0) would come back nil: each record lists those pointers beside its frames, by
// path name, so adding, removing or reordering pointer fields leaves older records readable.
// Gob matches fields by Go name, not by json tag: renaming a field of sample.Frame drops it from records written
// before the rename (up to 7 days of tier 0).

const gobMark = 0x00 // first inflated byte of a gob tier-0 record; a JSON record starts with '['

type t0Record struct {
	Frames []sample.Frame
	Paths  []string // t0Ptrs' names when written; zeroPtr.Field indexes this
	Zero   []zeroPtr
}

// zeroPtr is a pointer that was non-nil and zero: Frames index, Paths index, slice index on a path through a slice.
type zeroPtr struct{ Frame, Field, Elem uint32 }

// ptrPath reaches one pointer-to-scalar field of sample.Frame by field indices, through at most one slice.
type ptrPath struct {
	outer []int // to the pointer, or to the slice when slice is set
	slice bool
	inner []int // from a slice element to the pointer
	name  string // dotted Go field names, e.g. "Win.GPU[].PState"
}

var (
	t0Ptrs  = ptrPaths(reflect.TypeFor[sample.Frame]())
	t0Names = func() []string {
		out := make([]string, len(t0Ptrs))
		for i, p := range t0Ptrs {
			out[i] = p.name
		}
		return out
	}()
	t0ByName = func() map[string]int {
		m := make(map[string]int, len(t0Ptrs))
		for i, p := range t0Ptrs {
			m[p.name] = i
		}
		return m
	}()
)

// ptrPaths lists every path to a pointer-to-scalar in t. It panics on a path that zeroPtr cannot address.
func ptrPaths(t reflect.Type) []ptrPath {
	var out []ptrPath
	var visit func(t reflect.Type, at ptrPath, name string)
	visit = func(t reflect.Type, at ptrPath, name string) {
		switch t.Kind() {
		case reflect.Pointer:
			if t.Elem().Kind() == reflect.Struct {
				visit(t.Elem(), at, name)
			} else if hasPtr(t.Elem()) {
				panic(fmt.Sprintf("store: %s: a pointer to a pointer-holding %s; the tier-0 zero list cannot address it", name, t.Elem().Kind()))
			} else {
				at.name = name
				out = append(out, at)
			}
		case reflect.Struct:
			for i := range t.NumField() {
				f := t.Field(i)
				if !f.IsExported() || !hasPtr(f.Type) {
					continue
				}
				next := at
				if at.slice {
					next.inner = append(slices.Clone(at.inner), i)
				} else {
					next.outer = append(slices.Clone(at.outer), i)
				}
				visit(f.Type, next, strings.TrimPrefix(name+"."+f.Name, "."))
			}
		case reflect.Slice, reflect.Array:
			if at.slice {
				panic(fmt.Sprintf("store: %s: a pointer path crosses two slices; zeroPtr has one Elem", name))
			}
			at.slice = true
			visit(t.Elem(), at, name+"[]")
		default:
			panic(fmt.Sprintf("store: %s: a pointer path crosses a %s; the tier-0 zero list cannot address it", name, t.Kind()))
		}
	}
	visit(t, ptrPath{}, "")
	return out
}

func hasPtr(t reflect.Type) bool {
	switch t.Kind() {
	case reflect.Pointer, reflect.Interface:
		return true
	case reflect.Struct:
		for i := range t.NumField() {
			if f := t.Field(i); f.IsExported() && hasPtr(f.Type) {
				return true
			}
		}
	case reflect.Slice, reflect.Array:
		return hasPtr(t.Elem())
	case reflect.Map:
		return hasPtr(t.Key()) || hasPtr(t.Elem())
	}
	return false
}

// field follows idx from v, through pointers to structs; false at a nil one.
func field(v reflect.Value, idx []int) (reflect.Value, bool) {
	for _, i := range idx {
		if v.Kind() == reflect.Pointer {
			if v.IsNil() {
				return v, false
			}
			v = v.Elem()
		}
		v = v.Field(i)
	}
	return v, true
}

// at is p's pointer in frame v, at slice index elem when p crosses a slice.
func (p ptrPath) at(v reflect.Value, elem int) (reflect.Value, bool) {
	v, ok := field(v, p.outer)
	if ok && p.slice {
		if elem >= v.Len() {
			return v, false
		}
		v, ok = field(v.Index(elem), p.inner)
	}
	return v, ok
}

// encodeT0 is a tier-0 payload before compression: gobMark, then gob(t0Record).
func encodeT0(fs []sample.Frame) ([]byte, error) {
	rec := t0Record{Frames: fs, Paths: t0Names}
	for i := range fs {
		v := reflect.ValueOf(&fs[i]).Elem()
		for k, p := range t0Ptrs {
			n := 1
			if p.slice {
				n = 0
				if s, ok := field(v, p.outer); ok {
					n = s.Len()
				}
			}
			for e := range n {
				if ptr, ok := p.at(v, e); ok && !ptr.IsNil() && ptr.Elem().IsZero() {
					rec.Zero = append(rec.Zero, zeroPtr{uint32(i), uint32(k), uint32(e)})
				}
			}
		}
	}
	var b bytes.Buffer
	b.WriteByte(gobMark)
	err := gob.NewEncoder(&b).Encode(&rec)
	return b.Bytes(), err
}

// decodeT0 decodes an inflated encodeT0 payload and re-points the listed pointers to zero.
func decodeT0(p []byte, v *[]sample.Frame) error {
	if len(p) == 0 || p[0] != gobMark {
		return errors.New("store: not a gob tier-0 record")
	}
	var rec t0Record
	if err := gob.NewDecoder(bytes.NewReader(p[1:])).Decode(&rec); err != nil {
		return err
	}
	for _, z := range rec.Zero {
		if int(z.Frame) >= len(rec.Frames) || int(z.Field) >= len(rec.Paths) {
			continue // corrupt entry
		}
		k, known := t0ByName[rec.Paths[z.Field]]
		if !known {
			continue // a field removed or renamed since the record was written
		}
		ptr, ok := t0Ptrs[k].at(reflect.ValueOf(&rec.Frames[z.Frame]).Elem(), int(z.Elem))
		if ok && ptr.IsNil() { // never overwrite a value
			ptr.Set(reflect.New(ptr.Type().Elem()))
		}
	}
	*v = rec.Frames
	return nil
}
