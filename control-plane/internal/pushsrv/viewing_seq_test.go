package pushsrv

import (
	"testing"
	"time"
)

func TestViewingDropsAHeartbeatThatOvertookItsClear(t *testing.T) {
	var v viewing
	now := time.Now()
	v.set("m1", "d", "s1", 1, now)
	v.set("m1", "d", "", 3, now)   // the clear, seq 3
	v.set("m1", "d", "s1", 2, now) // the heartbeat sent before it, arriving late
	if v.on("m1", "s1", now) {
		t.Fatal("a late heartbeat suppressed pushes after the clear")
	}
	v.set("m1", "d", "s1", 4, now) // a genuinely newer report still counts
	if !v.on("m1", "s1", now) {
		t.Fatal("a newer report was dropped")
	}
}

func TestViewingWithoutSeqKeepsArrivalOrder(t *testing.T) {
	var v viewing
	now := time.Now()
	v.set("m1", "d", "s1", 0, now)
	v.set("m1", "d", "", 0, now)
	if v.on("m1", "s1", now) || len(v.byMember) != 0 {
		t.Fatal("an unsequenced clear must delete the entry")
	}
	v.set("m1", "d", "s1", 5, now)
	v.set("m1", "d", "s2", 0, now) // an older Console without seq is applied as before
	if !v.on("m1", "s2", now) {
		t.Fatal("an unsequenced report was dropped")
	}
}

func TestViewingSeqMarkExpiresWithoutASweep(t *testing.T) {
	var v viewing
	now := time.Now()
	v.set("m1", "d", "", 9, now)
	// Inside the TTL a lower seq is late; past it, the age check alone lets it through even
	// when no sweep has run (the sweep is rate limited, so it may not have).
	v.set("m1", "d", "s1", 2, now.Add(seqTTL-time.Second))
	if v.on("m1", "s1", now.Add(seqTTL-time.Second)) {
		t.Fatal("a late report inside the TTL was applied")
	}
	v.set("m1", "d", "s1", 2, now.Add(seqTTL+time.Second))
	if !v.on("m1", "s1", now.Add(seqTTL+time.Second)) {
		t.Fatal("an expired seq mark still dropped a report")
	}
}

func TestViewingSeqMarksDoNotTakeOnScreenSlots(t *testing.T) {
	var v viewing
	now := time.Now()
	v.set("m1", "watcher", "s1", 1, now)
	// Many other devices open and leave: their clears must not evict the one still on screen.
	for i := 0; i < 3*maxViewDevices; i++ {
		d := "tab" + string(rune('a'+i%26)) + string(rune('A'+i/26))
		v.set("m1", d, "s9", int64(1), now)
		v.set("m1", d, "", int64(2), now)
	}
	if !v.on("m1", "s1", now) {
		t.Fatal("a device on screen was evicted by other devices' clears")
	}
}

func TestViewingKeepsAClearUnderChurn(t *testing.T) {
	var v viewing
	now := time.Now()
	v.set("m1", "d", "s1", 1, now)
	v.set("m1", "d", "", 3, now)
	for i := 0; i < maxViewDevices+4; i++ { // churn of on-screen devices
		v.set("m1", "x"+string(rune('a'+i)), "s2", 1, now)
	}
	v.set("m1", "d", "s1", 2, now) // the heartbeat that overtook the clear
	if v.on("m1", "s1", now) {
		t.Fatal("a late heartbeat revived the view after its clear was crowded out")
	}
}

func TestViewingFullSeqMarksKeepTheYoungOnes(t *testing.T) {
	var v viewing
	now := time.Now()
	v.set("m1", "d", "", 3, now) // the oldest mark by a clear margin
	at := now
	for i := 0; i < maxSeqDevices+8; i++ {
		at = at.Add(time.Millisecond)
		v.set("m1", "other"+string(rune('a'+i%26))+string(rune('A'+i/26)), "s9", 1, at)
	}
	if n := len(v.seqs["m1"]); n > maxSeqDevices {
		t.Fatalf("%d seq marks on record", n)
	}
	v.set("m1", "d", "s1", 2, at) // the heartbeat that overtook the clear
	if v.on("m1", "s1", at) {
		t.Fatal("a young mark was evicted by other devices")
	}
	// A device that did not get a mark still works in arrival order.
	late := "otherZ" + "Z"
	v.set("m1", late, "s5", 1, at)
	if !v.on("m1", "s5", at) {
		t.Fatal("an unrecorded device's report was refused")
	}
	v.set("m1", late, "", 2, at)
	if v.on("m1", "s5", at) {
		t.Fatal("an unrecorded device's clear was not applied")
	}
}

func TestViewingFullSeqMarksGiveUpTheOldestSettledOne(t *testing.T) {
	var v viewing
	now := time.Now()
	v.set("m1", "oldest", "", 3, now)
	v.set("m1", "second", "", 3, now.Add(time.Millisecond))
	for i := 2; i < maxSeqDevices; i++ {
		v.set("m1", "other"+string(rune('a'+i%26))+string(rune('A'+i/26)), "", 1, now.Add(time.Second))
	}
	if n := len(v.seqs["m1"]); n != maxSeqDevices {
		t.Fatalf("%d seq marks on record, want a full set", n)
	}
	// At the settle age the oldest mark is still kept.
	at := now.Add(seqSettle)
	v.set("m1", "early", "", 1, at)
	if _, ok := v.seqs["m1"]["early"]; ok {
		t.Fatal("a mark no older than seqSettle was given up")
	}
	at = at.Add(time.Millisecond)
	v.set("m1", "new", "s1", 1, at)
	v.set("m1", "new", "", 3, at)
	v.set("m1", "new", "s1", 2, at) // the heartbeat that overtook the clear
	if v.on("m1", "s1", at) {
		t.Fatal("a new device at the bound was not protected")
	}
	if _, ok := v.seqs["m1"]["oldest"]; ok {
		t.Fatal("the oldest mark was not the one given up")
	}
	if _, ok := v.seqs["m1"]["second"]; !ok || len(v.seqs["m1"]) != maxSeqDevices {
		t.Fatalf("more than one mark was given up: %d on record", len(v.seqs["m1"]))
	}
}
