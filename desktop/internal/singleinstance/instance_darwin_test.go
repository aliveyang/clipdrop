//go:build darwin

package singleinstance

import (
	"fmt"
	"testing"
	"time"
)

func TestAcquireDarwinSingleInstance(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	name := fmt.Sprintf("ClipDropTestLock-%d", time.Now().UnixNano())
	l1, ok1 := Acquire(name)
	if !ok1 || l1 == nil {
		t.Fatalf("first Acquire should succeed")
	}
	defer l1.Release()

	l2, ok2 := Acquire(name)
	if ok2 || l2 != nil {
		if l2 != nil {
			l2.Release()
		}
		t.Fatalf("second Acquire while locked should fail")
	}

	l1.Release()

	l3, ok3 := Acquire(name)
	if !ok3 || l3 == nil {
		t.Fatalf("Acquire after Release should succeed")
	}
	l3.Release()
}
