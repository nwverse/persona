package supervisequeue

import (
	"fmt"
	"reflect"
	"testing"
	"time"
)

// Clone shares nothing, in no field a signal has now or gets later.
func TestSignalCloneSharesNothing(t *testing.T) {
	var g Signal
	fill(reflect.ValueOf(&g).Elem())
	g.ReservedFrom = &Owner{route: "main"}
	g.RetryHold = Hold{}.Retry(time.Now(), time.Hour).RememberRoute("bg", "bg")
	c := g.Clone()
	if !reflect.DeepEqual(g, c) {
		t.Fatalf("a copy differs:\n%+v\n%+v", g, c)
	}
	mine, theirs := map[uintptr]string{}, map[uintptr]string{}
	reach(reflect.ValueOf(g), "Signal", mine)
	reach(reflect.ValueOf(c), "Signal", theirs)
	if len(mine) < 26 {
		t.Fatalf("only %d references were looked at: %v", len(mine), mine)
	}
	for at, name := range mine {
		if _, shared := theirs[at]; shared {
			t.Errorf("%s is shared with the copy", name)
		}
	}
	empty := Signal{Evidence: []string{}, MergedPRs: []string{}, Outage: &Outage{TurnKeys: []OutageTurnKey{}}}
	if c := empty.Clone(); !reflect.DeepEqual(empty, c) || c.Evidence == nil || c.BlockerPRs != nil || c.Outage.TurnKeys == nil {
		t.Errorf("nil and empty lists are not what they were: %+v", c)
	}
}

// fill gives every exported field a value, and every list one element.
func fill(v reflect.Value) {
	switch v.Kind() {
	case reflect.Pointer:
		v.Set(reflect.New(v.Type().Elem()))
		fill(v.Elem())
	case reflect.Slice:
		v.Set(reflect.MakeSlice(v.Type(), 1, 1))
		fill(v.Index(0))
	case reflect.Struct:
		if v.Type() == reflect.TypeFor[time.Time]() {
			v.Set(reflect.ValueOf(time.Unix(42, 0).UTC()))
			return
		}
		for i := range v.NumField() {
			if v.Field(i).CanSet() {
				fill(v.Field(i))
			}
		}
	case reflect.String:
		v.SetString("x")
	case reflect.Bool:
		v.SetBool(true)
	case reflect.Int, reflect.Int64:
		v.SetInt(1)
	case reflect.Map, reflect.Interface, reflect.Func, reflect.Chan:
		panic(fmt.Sprintf("a signal has a %s now: have Clone copy it", v.Type()))
	}
}

// reach notes where everything v points to is.
func reach(v reflect.Value, name string, at map[uintptr]string) {
	switch v.Kind() {
	case reflect.Pointer:
		if !v.IsNil() && v.Type().Elem().Size() > 0 {
			at[v.Pointer()] = name
			reach(v.Elem(), name, at)
		}
	case reflect.Slice:
		if v.Len() > 0 {
			at[v.Pointer()] = name
			for i := range v.Len() {
				reach(v.Index(i), name, at)
			}
		}
	case reflect.Struct:
		if v.Type() == reflect.TypeFor[time.Time]() {
			return
		}
		for i := range v.NumField() {
			reach(v.Field(i), name+"."+v.Type().Field(i).Name, at)
		}
	}
}
