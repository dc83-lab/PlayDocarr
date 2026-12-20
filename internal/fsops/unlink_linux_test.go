//go:build linux

package fsops

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestUnlinkSecondNameRemovesOneOfTwoNames(t *testing.T) {
	d := t.TempDir()
	a, b := filepath.Join(d, "a"), filepath.Join(d, "b")
	write(t, a, "copy")
	if err := LinkNoReplace(a, b); err != nil {
		t.Fatal(err)
	}
	if err := UnlinkSecondName(a, b); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(a); !os.IsNotExist(err) {
		t.Fatalf("%s should be gone (err %v)", a, err)
	}
	if readString(b) != "copy" {
		t.Fatal("the kept name lost the data")
	}
	// A second call finds one name only and changes nothing.
	if err := UnlinkSecondName(a, b); !errors.Is(err, ErrNotSecondName) {
		t.Fatalf("want ErrNotSecondName, got %v", err)
	}
	if readString(b) != "copy" {
		t.Fatal("the kept name changed")
	}
}

func TestUnlinkSecondNameRefuses(t *testing.T) {
	cases := map[string]func(t *testing.T, a, b string){
		"two different files": func(t *testing.T, a, b string) {
			write(t, a, "copy")
			write(t, b, "copy")
		},
		"a third name": func(t *testing.T, a, b string) {
			write(t, a, "copy")
			if err := LinkNoReplace(a, b); err != nil {
				t.Fatal(err)
			}
			if err := LinkNoReplace(a, a+".third"); err != nil {
				t.Fatal(err)
			}
		},
		"kept name missing": func(t *testing.T, a, b string) {
			write(t, a, "copy")
		},
		"a symlink": func(t *testing.T, a, b string) {
			write(t, b, "copy")
			if err := os.Symlink(b, a); err != nil {
				t.Fatal(err)
			}
		},
	}
	for name, setup := range cases {
		t.Run(name, func(t *testing.T) {
			d := t.TempDir()
			a, b := filepath.Join(d, "a"), filepath.Join(d, "b")
			setup(t, a, b)
			if err := UnlinkSecondName(a, b); !errors.Is(err, ErrNotSecondName) {
				t.Fatalf("want ErrNotSecondName, got %v", err)
			}
			if _, err := os.Lstat(a); err != nil {
				t.Fatalf("%s was removed: %v", a, err)
			}
		})
	}
	d := t.TempDir()
	a := filepath.Join(d, "a")
	write(t, a, "copy")
	if err := UnlinkSecondName(a, a); !errors.Is(err, ErrNotSecondName) || readString(a) != "copy" {
		t.Fatalf("one name as both: %v", err)
	}
}
