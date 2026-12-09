package xapi

import (
	"fmt"
	"reflect"
)

func enforceSchemaLimits(s *schema, o options) error {
	if o.limits.MaxColumns > 0 || o.exactLimits {
		for _, d := range s.datasets {
			if limitCountExceeded(len(d.fields), o.limits.MaxColumns, o.exactLimits) {
				return fmt.Errorf("xapi: column limit exceeded for %s", d.name)
			}
		}
	}
	if o.strict {
		for _, f := range s.params {
			if isPrecisionLossField(s.typ.FieldByIndex(f.index).Type, f.typ) {
				return fmt.Errorf("xapi: %s cannot bind %s to floating-point field in strict mode", f.name, f.typ)
			}
		}
		for _, d := range s.datasets {
			for _, f := range d.fields {
				if isPrecisionLossField(d.elem.FieldByIndex(f.index).Type, f.typ) {
					return fmt.Errorf("xapi: %s.%s cannot bind %s to floating-point field in strict mode", d.name, f.name, f.typ)
				}
			}
		}
	}
	return nil
}

func isPrecisionLossField(t reflect.Type, typ string) bool {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	if isOptionalType(t) {
		v, _ := t.FieldByName("Value")
		t = v.Type
	}
	return (typ == "DECIMAL" || typ == "BIGDECIMAL") && (t.Kind() == reflect.Float32 || t.Kind() == reflect.Float64)
}
func enforceValueLimits(root reflect.Value, s *schema, o options) error {
	for root.Kind() == reflect.Pointer {
		root = root.Elem()
	}
	if limitCountExceeded(len(s.datasets), o.limits.MaxDatasets, o.exactLimits) {
		return fmt.Errorf("xapi: dataset limit exceeded")
	}
	for i := range s.params {
		f := &s.params[i]
		if err := enforceScalarLimit(root.FieldByIndex(f.index), f, valuePath{field: f.name}, o); err != nil {
			return err
		}
	}
	for k := range s.datasets {
		d := &s.datasets[k]
		rows := root.FieldByIndex(d.index)
		if limitCountExceeded(rows.Len(), o.limits.MaxRows, o.exactLimits) {
			return fmt.Errorf("xapi: row limit exceeded for %s", d.name)
		}
		for i := range rows.Len() {
			rv := rows.Index(i)
			current := rv
			var original reflect.Value
			if d.tracked {
				current = rv.FieldByName("Current")
				original = rv.FieldByName("Original")
				if o.limits.MaxDepth > 0 && !original.IsNil() && o.limits.MaxDepth <= 1 {
					return fmt.Errorf("xapi: XML/JSON depth limit exceeded")
				}
			} else if d.orgRowIndex != nil {
				original = rv.FieldByIndex(d.orgRowIndex)
				if o.limits.MaxDepth > 0 && !original.IsNil() && o.limits.MaxDepth <= 1 {
					return fmt.Errorf("xapi: XML/JSON depth limit exceeded")
				}
			}
			for j := range d.fields {
				f := &d.fields[j]
				if err := enforceScalarLimit(current.FieldByIndex(f.index), f, valuePath{d.name, i, f.name, false}, o); err != nil {
					return err
				}
				if original.IsValid() && !original.IsNil() {
					if err := enforceScalarLimit(original.Elem().FieldByIndex(f.index), f, valuePath{d.name, i, f.name, true}, o); err != nil {
						return err
					}
				}
			}
		}
	}
	return nil
}

// valuePath names a checked value in a limit error. It is formatted only
// when a limit is exceeded, not for every value checked.
type valuePath struct {
	dataset string
	row     int
	field   string
	org     bool
}

func (p valuePath) String() string {
	switch {
	case p.dataset == "":
		return p.field
	case p.org:
		return fmt.Sprintf("%s[%d].OrgRow.%s", p.dataset, p.row, p.field)
	default:
		return fmt.Sprintf("%s[%d].%s", p.dataset, p.row, p.field)
	}
}

func enforceScalarLimit(v reflect.Value, f *field, path valuePath, o options) error {
	typ := f.typ
	value, missing, null := f.plan.state(v)
	if missing || null || !value.IsValid() {
		return nil
	}
	if typ == "BLOB" {
		if value.Kind() == reflect.Slice && limitBytesExceeded(int64(value.Len()), o.limits.MaxBlobBytes, o.exactLimits) {
			return fmt.Errorf("xapi: blob limit exceeded for %s", path.String())
		}
		return nil
	}
	if o.limits.MaxScalarBytes <= 0 && !o.exactLimits {
		return nil
	}
	if f.plan.compiled {
		if f.plan.lenAtMost(value, o.limits.MaxScalarBytes) {
			return nil
		}
	} else if scalarLenAtMost(value, o.limits.MaxScalarBytes) {
		return nil
	}
	var lexical string
	var err error
	if f.plan.compiled {
		lexical, err = f.plan.encode(value, typ)
	} else {
		lexical, err = encodeScalarValue(value, typ)
	}
	if err != nil {
		return err
	}
	if limitBytesExceeded(int64(len(lexical)), o.limits.MaxScalarBytes, o.exactLimits) {
		return fmt.Errorf("xapi: scalar limit exceeded for %s", path.String())
	}
	return nil
}
func limitCountExceeded(n, max int, exact bool) bool {
	return n > max && (max > 0 || exact)
}

func limitBytesExceeded(n, max int64, exact bool) bool {
	return n > max && (max > 0 || exact)
}
