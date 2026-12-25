package secretbox

import (
	"bytes"
	"errors"
	"testing"
)

func newBox(t *testing.T, fill byte) *Box {
	t.Helper()
	b, err := New(bytes.Repeat([]byte{fill}, KeySize))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// 같은 키를 쓰는 다른 서버에서도 풀린다. 같은 값을 두 번 암호화하면 암호문이 다르고, 암호문에 원래 값이 보이지 않는다.
func TestSealAndOpen(t *testing.T) {
	one, two := newBox(t, 1), newBox(t, 1)
	for _, value := range []string{"", "secret-value", "비밀값"} {
		first, second := one.Seal(value, "row/1"), one.Seal(value, "row/1")
		if bytes.Equal(first, second) {
			t.Errorf("%q was sealed twice to the same bytes", value)
		}
		if value != "" && bytes.Contains(first, []byte(value)) {
			t.Errorf("the sealed bytes contain %q", value)
		}
		for _, sealed := range [][]byte{first, second} {
			if got, err := two.Open(sealed, "row/1"); err != nil || got != value {
				t.Errorf("Open = %q, %v, want %q", got, err, value)
			}
		}
	}
}

// 키나 용도가 다르거나, 암호문이 한 비트라도 바뀌거나 잘리면 풀리지 않는다.
func TestOpenRejects(t *testing.T) {
	b := newBox(t, 1)
	sealed := b.Seal("secret-value", "access_token/1")
	for name, open := range map[string]func() (string, error){
		"another key":    func() (string, error) { return newBox(t, 2).Open(sealed, "access_token/1") },
		"another row":    func() (string, error) { return b.Open(sealed, "access_token/2") },
		"another column": func() (string, error) { return b.Open(sealed, "refresh_token/1") },
		"cut short":      func() (string, error) { return b.Open(sealed[:len(sealed)-1], "access_token/1") },
		"too short":      func() (string, error) { return b.Open(sealed[:5], "access_token/1") },
		"empty":          func() (string, error) { return b.Open(nil, "access_token/1") },
	} {
		if got, err := open(); !errors.Is(err, ErrCannotOpen) || got != "" {
			t.Errorf("%s: Open = %q, %v, want ErrCannotOpen", name, got, err)
		}
	}
	for i := range sealed {
		changed := bytes.Clone(sealed)
		changed[i] ^= 1
		if got, err := b.Open(changed, "access_token/1"); !errors.Is(err, ErrCannotOpen) || got != "" {
			t.Errorf("byte %d changed: Open = %q, %v, want ErrCannotOpen", i, got, err)
		}
	}
}

func TestNewRejectsKeySize(t *testing.T) {
	for _, size := range []int{0, 16, 24, 31, 33} {
		if _, err := New(make([]byte, size)); err == nil {
			t.Errorf("a %d-byte key was accepted", size)
		}
	}
}

// 같은 키의 다른 서버도 같은 비교값을 낸다. 키, 값, 용도 가운데 하나라도 다르면 비교값이 다르고, 값과 용도의 경계를 옮겨도 다르다.
func TestMAC(t *testing.T) {
	want := newBox(t, 1).MAC("value", "row/1")
	if got := newBox(t, 1).MAC("value", "row/1"); !bytes.Equal(got, want) {
		t.Error("two boxes with the same key disagree")
	}
	for name, got := range map[string][]byte{
		"another key":      newBox(t, 2).MAC("value", "row/1"),
		"another value":    newBox(t, 1).MAC("other", "row/1"),
		"another purpose":  newBox(t, 1).MAC("value", "row/2"),
		"shifted boundary": newBox(t, 1).MAC("1value", "row/"),
	} {
		if bytes.Equal(got, want) {
			t.Errorf("%s gave the same MAC", name)
		}
	}
}

func TestOverhead(t *testing.T) {
	if got := len(newBox(t, 1).Seal("value", "row/1")); got != len("value")+Overhead {
		t.Errorf("sealed length = %d, want %d", got, len("value")+Overhead)
	}
}
