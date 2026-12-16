package core

import (
	"bytes"
	"errors"
	"testing"

	"github.com/stretchr/testify/require"
)

func address(b byte) []byte { return bytes.Repeat([]byte{b}, AddrLen) }

func testConfig(t *testing.T) *Config {
	t.Helper()
	c, err := NewConfig([][]byte{address(3), address(1), address(2), address(1)}, address(9), [][]byte{address(8), address(7)}, 100, 5000)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestRecoveryLockValidation(t *testing.T) {
	tooMany := make([][]byte, MaxFeePayers+1)
	for i := range tooMany {
		tooMany[i] = address(byte(10 + i))
	}
	bad := []struct {
		name               string
		list               [][]byte
		rec                []byte
		payers             [][]byte
		height, expiryTime int64
	}{
		{"empty list", nil, address(9), [][]byte{address(8)}, 1, 2},
		{"listed recovery", [][]byte{address(1)}, address(1), [][]byte{address(8)}, 1, 2},
		{"listed payer", [][]byte{address(1)}, address(9), [][]byte{address(1)}, 1, 2},
		{"payer is recovery", [][]byte{address(1)}, address(9), [][]byte{address(9)}, 1, 2},
		{"no payers", [][]byte{address(1)}, address(9), nil, 1, 2},
		{"too many payers", [][]byte{address(1)}, address(9), tooMany, 1, 2},
		{"short listed", [][]byte{{1}}, address(9), [][]byte{address(8)}, 1, 2},
		{"long listed (module or contract)", [][]byte{bytes.Repeat([]byte{1}, 32)}, address(9), [][]byte{address(8)}, 1, 2},
		{"short recovery", [][]byte{address(1)}, []byte{9}, [][]byte{address(8)}, 1, 2},
		{"short payer", [][]byte{address(1)}, address(9), [][]byte{{8}}, 1, 2},
		{"zero height", [][]byte{address(1)}, address(9), [][]byte{address(8)}, 0, 2},
		{"zero expiry", [][]byte{address(1)}, address(9), [][]byte{address(8)}, 1, 0},
	}
	for _, c := range bad {
		if _, err := NewConfig(c.list, c.rec, c.payers, c.height, c.expiryTime); err == nil {
			t.Errorf("%s: accepted", c.name)
		}
	}
}

func TestRecoveryLockWindowAndListing(t *testing.T) {
	c := testConfig(t)
	cases := []struct {
		h, ts int64
		want  bool
	}{{99, 10, false}, {100, 10, true}, {100000, 4999, true}, {100000, 5000, false}, {100, 6000, false}}
	for _, x := range cases {
		if c.Active(x.h, x.ts) != x.want {
			t.Errorf("Active(%d,%d) != %v", x.h, x.ts, x.want)
		}
	}
	if !c.HeightActive(100) || c.HeightActive(99) {
		t.Fatal("HeightActive")
	}
	if !c.IsListed(address(2)) || c.IsListed(address(4)) {
		t.Fatal("listing")
	}
	if !c.IsFeePayer(address(7)) || !c.IsFeePayer(address(8)) || c.IsFeePayer(address(9)) {
		t.Fatal("fee payers")
	}
	l := c.Listed()
	if len(l) != 3 || l[0][0] != 1 || l[1][0] != 2 || l[2][0] != 3 {
		t.Fatalf("sorted unique list wrong: %v", l)
	}
	l[0][0] = 77
	if !bytes.Equal(c.Listed()[0], address(1)) {
		t.Fatal("Listed must return copies")
	}
	if p := c.FeePayers(); len(p) != 2 || p[0][0] != 7 {
		t.Fatalf("fee payers order %v", p)
	}
}

func TestRecoveryLockRegistry(t *testing.T) {
	c := testConfig(t)
	r := NewRegistry()
	denied := errors.New("wrong signer")
	rule := func(cfg *Config, ctx, msg any, signer []byte) error {
		if ctx != "active" || msg != "exit" || !cfg.IsListed(signer) {
			return denied
		}
		return nil
	}
	r.Register("/exit", rule)
	require.NoError(t, r.Check(c, "active", "/exit", "exit", address(1)))
	require.ErrorIs(t, r.Check(c, "active", "/exit", "exit", address(4)), denied)
	require.ErrorIs(t, r.Check(c, "active", "/unknown", "exit", address(1)), errLock)
	require.Panics(t, func() { r.Register("/exit", rule) })
}
