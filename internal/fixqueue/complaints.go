package fixqueue

// "Something was wrong", kept per copy
// (docs/decisions/2026-12-18-held-original-purge-evidence.md, item 2a): every
// complaint a person makes about a published copy stays open on its fix until
// a person dismisses that very complaint (DismissComplaint), and an open one
// keeps the copy's held original. Nothing else closes it: not the kind
// confirmed again on any device, not the answer to the question the report
// opened, not another film's test, not a direct play of the copy.

import (
	"errors"
	"fmt"
	"slices"
	"time"
)

// Errors of AddComplaint and DismissComplaint a caller tells apart.
var (
	// ErrNotPublished: only a published copy (a done fix) can be complained of.
	ErrNotPublished = errors.New("fixqueue: this fix has no published copy to report")
	// ErrNoComplaint: the fix has no complaint with that id.
	ErrNoComplaint = errors.New("fixqueue: no such complaint on this fix")
	// ErrComplaintClosed: the complaint was dismissed already.
	ErrComplaintClosed = errors.New("fixqueue: this complaint was dismissed already")
)

// Where a complaint came from (Complaint.From).
const (
	ComplaintFromTest   = "test"   // the copy's test was answered "something was wrong"
	ComplaintFromReport = "report" // a published copy was reported
)

// ComplaintDismissed is how a complaint was closed (Complaint.Closed): a
// person dismissed it. There is no other way.
const ComplaintDismissed = "dismissed"

// Complaint is one "something was wrong" about a fix's published copy.
type Complaint struct {
	ID string `json:"id"`
	// DeviceID is the device the copy was not right on ("" = not known), and
	// Apps the player apps bound to it at that time.
	DeviceID string   `json:"device_id,omitempty"`
	Apps     []string `json:"apps,omitempty"`
	Symptom  string   `json:"symptom,omitempty"`
	From     string   `json:"from"`
	// At is when it was made; zero for a test answered before complaints
	// were kept.
	At time.Time `json:"at,omitzero"`
	By string    `json:"by,omitempty"`
	// ClosedAt, ClosedBy, Closed and Note are set once a person closed it.
	ClosedAt time.Time `json:"closed_at,omitzero"`
	ClosedBy string    `json:"closed_by,omitempty"`
	Closed   string    `json:"closed,omitempty"`
	Note     string    `json:"note,omitempty"`
}

// Open: nobody closed the complaint.
func (c Complaint) Open() bool { return c.Closed == "" }

// storedTestID is the id of the complaint read from a test answered
// "something was wrong" before complaints were kept.
func storedTestID(fixID string) string { return "test-" + fixID }

// AllComplaints are the fix's complaints, oldest first. A failed test with no
// complaint from it on record (stored before complaints were kept) reads as
// one open complaint with the id test-<fix id>, on the device the record
// itself names: "" for a plan's fix, whose plan names it.
func (r Record) AllComplaints() []Complaint {
	out := slices.Clone(r.Complaints)
	if r.CanaryStatus() != CanaryFailed ||
		slices.ContainsFunc(out, func(c Complaint) bool { return c.From == ComplaintFromTest }) {
		return out
	}
	return append([]Complaint{{ID: storedTestID(r.ID), DeviceID: r.DeviceID, From: ComplaintFromTest}}, out...)
}

// OpenComplaints are the fix's complaints nobody has dismissed.
func (r Record) OpenComplaints() []Complaint {
	return slices.DeleteFunc(r.AllComplaints(), func(c Complaint) bool { return !c.Open() })
}

// AddComplaint keeps an open complaint about the published copy of fix id
// (its id and, when zero, its time are set here) and returns the fix. A
// test's complaint that is open already is kept as it is, so an answer given
// again after a failure makes no second one. Nothing else on the fix changes.
func (w *Worker) AddComplaint(id string, c Complaint) (Record, error) {
	if c.From != ComplaintFromTest && c.From != ComplaintFromReport {
		return Record{}, fmt.Errorf("fixqueue: a complaint comes from a test or a report, not %q", c.From)
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	rec, ok, err := w.cfg.Store.Fix(id)
	switch {
	case err != nil:
		return rec, storeErr(err)
	case !ok:
		return rec, ErrNotFound
	case rec.State != StateDone:
		return rec, fmt.Errorf("%w: it is %s", ErrNotPublished, rec.State)
	}
	if c.From == ComplaintFromTest && slices.ContainsFunc(rec.Complaints, func(o Complaint) bool {
		return o.From == ComplaintFromTest && o.Open()
	}) {
		return rec, nil
	}
	c.ID = w.cfg.NewID()
	if c.At.IsZero() {
		c.At = w.clock.Now()
	}
	c.ClosedAt, c.ClosedBy, c.Closed, c.Note = time.Time{}, "", "", ""
	was := rec
	rec.Complaints = append(slices.Clone(rec.Complaints), c)
	if err := w.cfg.Store.SaveFix(rec); err != nil {
		return was, storeErr(err)
	}
	return rec, nil
}

// DismissComplaint closes one open complaint of fix id as dismissed by a
// person (by, with their note) and returns the fix. It releases that one hold
// on the copy's original and nothing else: it confirms nothing, and an
// original kept for good (SupersededUnseenAt) stays so.
func (w *Worker) DismissComplaint(id, complaintID, by, note string) (Record, error) {
	// The device of a test stored before complaints were kept is its plan's:
	// asked before the worker's lock is taken.
	device := ""
	if complaintID == storedTestID(id) {
		if rec, ok, err := w.cfg.Store.Fix(id); err == nil && ok {
			device = w.fixDevice(rec)
		}
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	rec, ok, err := w.cfg.Store.Fix(id)
	switch {
	case err != nil:
		return rec, storeErr(err)
	case !ok:
		return rec, ErrNotFound
	}
	all := rec.AllComplaints() // a copy: rec keeps its own until it is saved
	i := slices.IndexFunc(all, func(c Complaint) bool { return c.ID == complaintID })
	switch {
	case i < 0:
		return rec, ErrNoComplaint
	case !all[i].Open():
		return rec, ErrComplaintClosed
	}
	c := &all[i]
	if c.DeviceID == "" {
		c.DeviceID = device
	}
	c.ClosedAt, c.ClosedBy, c.Closed, c.Note = w.clock.Now(), by, ComplaintDismissed, note
	was := rec
	if complaintID == storedTestID(id) && len(all) > len(rec.Complaints) {
		// It was only read from the failed test until now: appended, closed.
		rec.Complaints = append(slices.Clone(rec.Complaints), *c)
	} else {
		// Any other is closed in place. One read from a failed test beside it
		// stays only read, so it is never stored open here.
		rec.Complaints = slices.DeleteFunc(all, func(x Complaint) bool {
			return x.ID == storedTestID(id) && x.Open()
		})
	}
	if err := w.cfg.Store.SaveFix(rec); err != nil {
		return was, storeErr(err)
	}
	w.cfg.Logf("fixes: a person dismissed complaint %s about the copy of fix %s", complaintID, id)
	return rec, nil
}

// fixDevice is the device a fix was made for (Config.FixDevice), or the one
// its record names. The caller does not hold w.mu.
func (w *Worker) fixDevice(rec Record) string {
	if w.cfg.FixDevice != nil {
		if d := w.cfg.FixDevice(rec); d != "" {
			return d
		}
	}
	return rec.DeviceID
}

// complaintDevices reads, for the reason a purge plan shows, the device of
// each fix with an open complaint that names none (by fix id), and the names
// of the devices open complaints are about (by device id). What cannot be
// read is absent: the complaint holds all the same. The caller does not hold
// w.mu.
func (w *Worker) complaintDevices() (devices, names map[string]string) {
	devices, names = map[string]string{}, map[string]string{}
	recs, err := w.cfg.Store.Fixes()
	if err != nil {
		return devices, names // the plan itself then fails on the same read
	}
	for _, r := range recs {
		for _, c := range r.OpenComplaints() {
			dev := c.DeviceID
			if dev == "" {
				dev = w.fixDevice(r)
				devices[r.ID] = dev
			}
			if _, asked := names[dev]; dev != "" && !asked && w.cfg.DeviceName != nil {
				names[dev] = w.cfg.DeviceName(dev)
			}
		}
	}
	return devices, names
}
