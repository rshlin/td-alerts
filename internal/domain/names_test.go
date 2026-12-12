package domain

import "testing"

func checkNames[T ~uint8](t *testing.T, enum string, names Names[T], count T) {
	t.Helper()
	if len(names) != int(count) {
		t.Errorf("%s: names up to value %d, constants up to %d", enum, len(names)-1, count-1)
	}
	for v := range count {
		if got, ok := names.Parse(names.Of(v)); !ok || got != v {
			t.Errorf("%s: value %d has the name %q, which is read as %d, %v", enum, v, names.Of(v), got, ok)
		}
	}
}

// Whoever adds a constant and forgets one of its places must learn it here.
func TestEveryConstantIsNamedAndImplemented(t *testing.T) {
	checkNames(t, "SeriesKind", KindNames, kindCount)
	checkNames(t, "BaseKind", BaseNames, baseCount)
	checkNames(t, "PairOp", OpNames, opCount)
	checkNames(t, "Mode", ModeNames, modeCount)
	checkNames(t, "Rearm", RearmNames, rearmCount)
	for kind := range kindCount {
		if seriesKinds[kind] == nil {
			t.Errorf("SeriesKind %d (%s) is not registered", kind, KindNames.Of(kind))
		}
	}
	for mode := range modeCount {
		if !mode.Known() {
			t.Errorf("Mode %d (%s) has no case in fires", mode, ModeNames.Of(mode))
		}
	}
}

func TestValueWithoutANameCannotBeNamed(t *testing.T) {
	names := Names[Mode]{0: "first", 2: "third"}
	for _, v := range []Mode{1, 3, 255} {
		if name := names.Of(v); name != "" {
			t.Errorf("value %d: %q", v, name)
		}
	}
	if v, ok := names.Parse(""); ok {
		t.Errorf("no name is read as %d", v)
	}
}
