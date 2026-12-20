package lane

import "testing"

func TestOneHolderAtATime(t *testing.T) {
	var l Lane
	if !l.TryAcquire("analysis", false) {
		t.Fatal("a free lane was refused")
	}
	if l.TryAcquire("fix", false) || l.Holder() != "analysis" {
		t.Fatal("two holders")
	}
	l.Release("fix") // not the holder: no effect
	if l.Holder() != "analysis" {
		t.Fatal("released by someone else")
	}
	l.Release("analysis")
	if !l.TryAcquire("fix", false) {
		t.Fatal("released lane refused")
	}
}

func TestPriorityWaiterGoesNext(t *testing.T) {
	var l Lane
	l.TryAcquire("analysis", false)
	if l.TryAcquire("fix", true) {
		t.Fatal("held lane given away")
	}
	l.Release("analysis")
	if l.TryAcquire("analysis", false) {
		t.Fatal("analysis took the lane from a waiting priority worker")
	}
	if !l.TryAcquire("fix", true) {
		t.Fatal("priority worker refused a free lane")
	}
	l.Release("fix")
	if !l.TryAcquire("analysis", false) {
		t.Fatal("lane not free after the priority worker finished")
	}
}

func TestUnwantFreesTheLaneForOthers(t *testing.T) {
	var l Lane
	l.TryAcquire("analysis", false)
	l.TryAcquire("fix", true)
	l.Release("analysis")
	l.Unwant("fix")
	if !l.TryAcquire("analysis", false) {
		t.Fatal("a withdrawn wait still blocks")
	}
}

func TestNilLaneIsAlwaysFree(t *testing.T) {
	var l *Lane
	if !l.TryAcquire("x", true) || l.Holder() != "" {
		t.Fatal("nil lane")
	}
	l.Release("x")
	l.Unwant("x")
}
