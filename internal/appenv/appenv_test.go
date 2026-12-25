package appenv_test

import (
	"bytes"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/sena-1212/liftoff/internal/appenv"
	"github.com/sena-1212/liftoff/internal/deploy"
	"github.com/sena-1212/liftoff/internal/secretbox"
)

const appID = 7

func newBox(t *testing.T, fill byte) *secretbox.Box {
	t.Helper()
	box, err := secretbox.New(bytes.Repeat([]byte{fill}, secretbox.KeySize))
	if err != nil {
		t.Fatal(err)
	}
	return box
}

func plain(name, value string) appenv.Set {
	return appenv.Set{Name: name, Value: &value, Secret: new(bool)}
}

func secret(name, value string) appenv.Set {
	yes := true
	return appenv.Set{Name: name, Value: &value, Secret: &yes}
}

func set(sets ...appenv.Set) appenv.Change { return appenv.Change{Set: sets} }

func apply(t *testing.T, box *secretbox.Box, current appenv.Version, change appenv.Change) appenv.Version {
	t.Helper()
	v, err := appenv.Apply(box, appID, current, change)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

// 기준 15: 넣을 수 없는 이름, 값, 크기는 까닭과 함께 거절한다. spec 요구 5에 없는 것은 막지 않는다.
func TestApplyChecksInput(t *testing.T) {
	box := newBox(t, 1)
	yes := true
	current := apply(t, box, appenv.Version{}, set(secret("KEPT", "v")))
	for name, c := range map[string]struct {
		set  appenv.Set
		want appenv.Code
	}{
		"empty name":              {plain("", "v"), appenv.InvalidName},
		"starts with a digit":     {plain("1A", "v"), appenv.InvalidName},
		"hyphen":                  {plain("A-B", "v"), appenv.InvalidName},
		"newline after the name":  {plain("A\n", "v"), appenv.InvalidName},
		"not ASCII":               {plain("이름", "v"), appenv.InvalidName},
		"used by Liftoff":         {plain("LIFTOFF_COMMIT_SHA", "v"), appenv.ReservedName},
		"NUL":                     {plain("A", "a\x00b"), appenv.InvalidValue},
		"port 0":                  {plain("PORT", "0"), appenv.InvalidPort},
		"port 65536":              {plain("PORT", "65536"), appenv.InvalidPort},
		"port with a sign":        {plain("PORT", "+80"), appenv.InvalidPort},
		"port with a space":       {plain("PORT", "80 "), appenv.InvalidPort},
		"empty port":              {plain("PORT", ""), appenv.InvalidPort},
		"secret port":             {secret("PORT", "80"), appenv.PortMustBePlain},
		"new name without value":  {appenv.Set{Name: "NEW", Secret: &yes}, appenv.ValueRequired},
		"secret to plain":         {appenv.Set{Name: "KEPT", Secret: new(bool)}, appenv.CannotBecomePlain},
		"secret to plain, value":  {plain("KEPT", "v"), appenv.CannotBecomePlain},
		"one byte over the limit": {plain("A", strings.Repeat("x", 65536-len("KEPTv")-len("A")+1)), appenv.TooLarge},
	} {
		_, err := appenv.Apply(box, appID, current, set(plain("GOOD", "v"), c.set))
		var rejected *appenv.Error
		if c.want == appenv.TooLarge {
			_, err = appenv.Apply(box, appID, current, set(c.set))
		}
		if !errors.As(err, &rejected) || rejected.Code != c.want {
			t.Errorf("%s: %v, want %s", name, err, c.want)
			continue
		}
		if c.want != appenv.TooLarge && rejected.Name != c.set.Name {
			t.Errorf("%s: the error names %q, want %q", name, rejected.Name, c.set.Name)
		}
	}
	for name, s := range map[string]appenv.Set{
		"lower case":              plain("path_like", "v"),
		"liftoff in lower case":   plain("liftoff_x", "v"),
		"underscore":              plain("_", "v"),
		"empty value":             secret("EMPTY", ""),
		"port 65535":              plain("PORT", "65535"),
		"exactly the limit":       plain("A", strings.Repeat("x", 65536-len("KEPTv")-len("A"))),
		"multibyte at the limit":  plain("A", strings.Repeat("가", (65536-len("KEPTv")-len("A"))/3)),
		"system name in the list": plain("PATH", "/x"),
	} {
		if _, err := appenv.Apply(box, appID, current, set(s)); err != nil {
			t.Errorf("%s: %v, want accepted", name, err)
		}
	}
}

// 요구 2: 종류를 고르지 않으면 비밀값이다. 브라우저 코드에 들어가는 이름과 PORT만 일반 변수이고, 이미 있으면 지금 종류를 지킨다.
func TestDefaultKind(t *testing.T) {
	box := newBox(t, 1)
	value := "8080"
	for name, want := range map[string]bool{
		"DATABASE_URL": true, "VITE": true, "MY_VITE_X": true, "vite_x": true,
		"VITE_X": false, "NEXT_PUBLIC_X": false, "REACT_APP_X": false, "PORT": false,
	} {
		v := apply(t, box, appenv.Version{}, set(appenv.Set{Name: name, Value: &value}))
		if v.Vars[0].Secret != want {
			t.Errorf("%s: secret = %t, want %t", name, v.Vars[0].Secret, want)
		}
	}
	current := apply(t, box, appenv.Version{}, set(plain("TOKEN", "a"), secret("VITE_KEY", "b")))
	next := apply(t, box, current, set(appenv.Set{Name: "TOKEN", Value: &value}, appenv.Set{Name: "VITE_KEY", Value: &value}))
	if next.Vars[0].Secret || !next.Vars[1].Secret {
		t.Errorf("kinds after new values = %t, %t, want plain and secret kept", next.Vars[0].Secret, next.Vars[1].Secret)
	}
}

// 기준 8, 11, 17: 바꾸지 않은 변수는 그대로 남고, 값은 넣은 그대로 풀린다. 비밀값으로 바꿀 때는 값을 다시 보내지 않아도 된다.
func TestApplyMergesAndOpens(t *testing.T) {
	box := newBox(t, 1)
	pem := "-----BEGIN KEY-----\nabc\n-----END KEY-----\n"
	first := apply(t, box, appenv.Version{}, set(plain("B", " b "), secret("A", pem), plain("C", ""), plain("PORT", "3000")))
	if first.Port == nil || *first.Port != 3000 {
		t.Fatalf("port = %v, want 3000", first.Port)
	}
	yes := true
	second := apply(t, box, first, appenv.Change{Unset: []string{"C", "MISSING"}, Set: []appenv.Set{{Name: "B", Secret: &yes}}})
	got, err := appenv.Open(newBox(t, 1), appID, second.Vars)
	want := []deploy.EnvVar{{Name: "A", Value: pem, Secret: true}, {Name: "B", Value: " b ", Secret: true}, {Name: "PORT", Value: "3000"}}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("opened variables differ from what was saved (%v)", err)
	}
	if second.Port == nil || *second.Port != 3000 {
		t.Errorf("port = %v after another change, want 3000", second.Port)
	}
	// 지우고 새로 넣으면 비밀값도 일반 변수가 된다. 요청 하나에 함께 있어도 같다.
	third := apply(t, box, second, appenv.Change{Unset: []string{"A", "PORT"}, Set: []appenv.Set{plain("A", "new")}})
	if third.Vars[0].Secret || third.Port != nil {
		t.Errorf("secret = %t, port = %v after replacing A and removing PORT", third.Vars[0].Secret, third.Port)
	}
	for name, open := range map[string]func() error{
		"another key": func() error { _, err := appenv.Open(newBox(t, 2), appID, second.Vars); return err },
		"another app": func() error { _, err := appenv.Open(box, appID+1, second.Vars); return err },
	} {
		if err := open(); !errors.Is(err, secretbox.ErrCannotOpen) {
			t.Errorf("%s: %v, want ErrCannotOpen", name, err)
		}
	}
}

// 기준 3, 4, 8: 일반 변수를 되돌리면 지문도 돌아오고, 비밀값은 같은 값을 다시 넣어도 바뀐다. 빌드 지문은 일반 변수만 본다.
func TestFingerprints(t *testing.T) {
	box := newBox(t, 1)
	base := apply(t, box, appenv.Version{}, set(plain("P", "1"), secret("S", "1")))
	same := func(name string, v appenv.Version, all, build bool) {
		t.Helper()
		if (v.Fingerprint == base.Fingerprint) != all || (v.BuildFingerprint == base.BuildFingerprint) != build {
			t.Errorf("%s: same as before = %t, build part %t, want %t and %t", name,
				v.Fingerprint == base.Fingerprint, v.BuildFingerprint == base.BuildFingerprint, all, build)
		}
	}
	changed := apply(t, box, base, set(plain("P", "2")))
	same("plain value", changed, false, false)
	same("plain value restored", apply(t, box, changed, set(plain("P", "1"))), true, true)
	same("secret set again", apply(t, box, base, set(secret("S", "1"))), false, true)
	same("plain added", apply(t, box, base, set(plain("Q", ""))), false, false)
	same("plain removed", apply(t, box, base, appenv.Change{Unset: []string{"P"}}), false, false)
	same("secret removed", apply(t, box, base, appenv.Change{Unset: []string{"S"}}), false, true)
	yes := true
	same("plain to secret", apply(t, box, base, set(appenv.Set{Name: "P", Secret: &yes})), false, false)
	same("nothing", apply(t, box, base, appenv.Change{}), true, true)
	if v := apply(t, box, base, appenv.Change{Unset: []string{"P", "S"}}); v.Fingerprint != "" || v.BuildFingerprint != "" {
		t.Error("a version without variables must have empty fingerprints")
	}
}

// 값은 오류 문구와 어떤 출력 형식에도 나오지 않는다.
func TestValuesStayOutOfText(t *testing.T) {
	_, err := appenv.Apply(newBox(t, 1), appID, appenv.Version{}, set(plain("PORT", "hidden-value")))
	v := deploy.EnvVar{Name: "A", Value: "hidden-value"}
	for _, text := range []string{err.Error(), fmt.Sprintf("%v %+v %#v %s", v, v, v, v), fmt.Sprintf("%v %+v", []deploy.EnvVar{v}, struct{ V deploy.EnvVar }{v})} {
		if strings.Contains(text, "hidden-value") {
			t.Error("a value was printed")
		}
	}
}
