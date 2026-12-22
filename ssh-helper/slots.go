package main

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
)

// This file is the store's layout for several tenants and several addresses (ADR 0152, addendum
// 2026-12-22):
//
//	<root>/known_hosts, store.lock, epoch
//	<root>/origins/<host>-<h8>/key, device.json, login.lock     the PRIMARY device (what 0.1.x wrote)
//	                          /origin.json, origin.lock         the claim on the origin-only names
//	                          /tenants/<slug32>-<h8>/key, device.json, login.lock, slot.json
//
// The primary keeps the address's folder, so a store written by 0.1.x is already a valid store.

// originClaim is origin.json: who holds the origin-only names (the address's folder, key path,
// alias and Host name). It survives logout, like the pin.
type originClaim struct {
	PrimaryMembership string `json:"primary_membership"`
	PrimaryTenant     string `json:"primary_tenant"`
}

// slotMeta is a tenant folder's slot.json: the binding the folder was made for.
type slotMeta struct {
	Origin     string `json:"origin"`
	Membership string `json:"membership"`
	Slug       string `json:"slug"`
}

// slotDir is one folder that can hold a device.
type slotDir struct {
	origin  string
	dir     string
	primary bool
}

func (sd slotDir) keyPath() string    { return filepath.Join(sd.dir, "key") }
func (sd slotDir) recordPath() string { return filepath.Join(sd.dir, "device.json") }
func (sd slotDir) metaPath() string   { return filepath.Join(sd.dir, "slot.json") }

func (s *store) primarySlot(origin string) slotDir {
	return slotDir{origin: origin, dir: s.originDir(origin), primary: true}
}

func (s *store) tenantsDir(origin string) string {
	return filepath.Join(s.originDir(origin), "tenants")
}

func (s *store) tenantSlot(origin, slug, membership string) slotDir {
	return slotDir{origin: origin, dir: filepath.Join(s.tenantsDir(origin), tenantFolder(slug, membership))}
}

func (s *store) claimPath(origin string) string {
	return filepath.Join(s.originDir(origin), "origin.json")
}
func (s *store) epochPath() string { return filepath.Join(s.root, "epoch") }

// --- the claim and slot.json --------------------------------------------------

// readClaim returns nil when the address has no claim.
func (s *store) readClaim(origin string) (*originClaim, error) {
	data, err := s.readPrivate(s.claimPath(origin))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var c originClaim
	if err := json.Unmarshal(data, &c); err != nil || !membershipRE.MatchString(c.PrimaryMembership) || !slugRE.MatchString(c.PrimaryTenant) {
		return nil, errors.New("origin.json is damaged")
	}
	return &c, nil
}

func (s *store) writeClaim(origin string, c originClaim) error {
	data, _ := json.MarshalIndent(c, "", "  ")
	return writeSecret(s.claimPath(origin), append(data, '\n'))
}

// slotMetaRead is a test seam called after each read of a slot.json.
var slotMetaRead func(path string)

func (s *store) readSlotMeta(sd slotDir) (*slotMeta, error) {
	data, err := s.readPrivate(sd.metaPath())
	if slotMetaRead != nil {
		slotMetaRead(sd.metaPath())
	}
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var m slotMeta
	if err := json.Unmarshal(data, &m); err != nil || checkOrigin(m.Origin) != nil || !membershipRE.MatchString(m.Membership) || !slugRE.MatchString(m.Slug) {
		return nil, errors.New("slot.json is damaged")
	}
	return &m, nil
}

func (s *store) writeSlotMeta(sd slotDir, m slotMeta) error {
	data, _ := json.MarshalIndent(m, "", "  ")
	return writeSecret(sd.metaPath(), append(data, '\n'))
}

// ensureSlotDir makes a slot's folder (and tenants/ for a tenant) with the same checks as the rest.
func (s *store) ensureSlotDir(sd slotDir) error {
	if err := s.ensureDirs(sd.origin); err != nil {
		return err
	}
	if sd.primary {
		return nil
	}
	for _, d := range []string{s.tenantsDir(sd.origin), sd.dir} {
		if err := makePrivateDir(d); err != nil {
			return err
		}
		if err := checkPrivateDir(d); err != nil {
			return err
		}
	}
	return nil
}

// --- records ------------------------------------------------------------------

// loadRecord reads and vets the record of a slot. errNotSignedIn: there is none.
func (s *store) loadRecord(sd slotDir) (device, error) {
	data, err := s.readPrivate(sd.recordPath())
	if errors.Is(err, fs.ErrNotExist) {
		return device{}, errNotSignedIn
	}
	if err != nil {
		return device{}, err
	}
	var d device
	if err := json.Unmarshal(data, &d); err != nil {
		return device{}, fmt.Errorf("the device record is damaged: %w", err)
	}
	bad := errors.New("the device record does not match this origin")
	if sd.origin != "" && d.Origin != sd.origin || checkOrigin(d.Origin) != nil || !validDeviceID(d.DeviceID) {
		return device{}, bad
	}
	if (d.Membership == "") != (d.Tenant == "") || d.Membership != "" && (!membershipRE.MatchString(d.Membership) || !slugRE.MatchString(d.Tenant) || !slugRE.MatchString(d.Slot)) {
		return device{}, bad
	}
	if sd.primary {
		if d.Alias != hostAlias(d.Origin) || s.originDir(d.Origin) != sd.dir {
			return device{}, bad
		}
	} else if d.Membership == "" || d.Alias != tenantAlias(d.Origin, d.Slot, d.Membership) || s.tenantSlot(d.Origin, d.Slot, d.Membership).dir != sd.dir {
		return device{}, bad
	}
	d.dir = sd.dir
	return d, nil
}

// loadDevice returns the primary slot's record, whatever the claim says (see inspectOrigin for
// the judged view).
func (s *store) loadDevice(origin string) (device, error) {
	return s.loadRecord(s.primarySlot(origin))
}

func (s *store) writeRecord(sd slotDir, d device) error {
	meta, err := json.MarshalIndent(d, "", "  ")
	if err != nil {
		return err
	}
	return writeSecret(sd.recordPath(), append(meta, '\n'))
}

func (s *store) writeKey(sd slotDir, priv ed25519.PrivateKey) error {
	keyPEM, err := encodeKey(priv)
	if err != nil {
		return err
	}
	return writeSecret(sd.keyPath(), keyPEM)
}

// slotOfDevice is the slot a loaded record came from.
func (s *store) slotOfDevice(d device) slotDir {
	if d.dir != "" && d.dir != s.originDir(d.Origin) {
		return slotDir{origin: d.Origin, dir: d.dir}
	}
	return s.primarySlot(d.Origin)
}

// --- the epoch ------------------------------------------------------------------

var epochRE = regexp.MustCompile(`^[0-9a-f]{32}$`)

// errNoEpoch: the epoch file does not exist (a store written by 0.1.x, or one nothing has used yet).
var errNoEpoch = errors.New("the store has no epoch yet")

// readEpoch returns the token. A missing file is errNoEpoch; an unreadable or malformed one is any
// other error. Nothing is ever defaulted: a deleted file must not make an old approval match.
func (s *store) readEpoch() (string, error) {
	data, err := s.readPrivate(s.epochPath())
	if errors.Is(err, fs.ErrNotExist) {
		return "", errNoEpoch
	}
	if err != nil {
		return "", fmt.Errorf("the store epoch cannot be read: %w", err)
	}
	t := strings.TrimSpace(string(data))
	if !epochRE.MatchString(t) {
		return "", errors.New("the store epoch file is malformed")
	}
	return t, nil
}

func newEpochToken() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(b[:]), nil
}

// writeEpoch replaces the token with the helper's ordinary file replacement (written and flushed
// under a temporary name, switched atomically, the folder flushed where the platform has such a
// flush) and reads it back. Any step that fails is an error and leaves the old file.
func (s *store) writeEpoch(token string) error {
	if err := writeSecretVia(s.epochPath(), []byte(token+"\n"), epochReplace); err != nil {
		return err
	}
	if err := epochFlush(s.root); err != nil {
		return fmt.Errorf("the epoch's folder could not be flushed: %w", err)
	}
	back, err := epochReadBack(s)
	if err != nil || back != token {
		return errors.New("the epoch did not read back as written")
	}
	return nil
}

// The steps of an epoch write, each a variable so that a test can make it fail. epochReplace is the
// platform's atomic replacement (replaceFile: POSIX rename semantics on Windows too, where os.Rename
// is not documented to be atomic), epochFlush the folder flush, epochReadBack the check afterwards.
var (
	epochReplace  = replaceFile
	epochFlush    = syncDir
	epochReadBack = func(s *store) (string, error) { return s.readEpoch() }
)

// lockStore takes the store-wide lock, the first of the lock order store, origin, slot, known_hosts.
func (s *store) lockStore(wait time.Duration) (func(), error) {
	if err := s.ensureDirs(""); err != nil {
		return nil, err
	}
	rel, err := s.lock(s.root, "store.lock", wait)
	if errors.Is(err, errLocked) {
		return nil, errors.New("another af-ssh-helper is changing the store; try again in a moment")
	}
	return rel, err
}

// ensureEpoch returns a valid epoch, creating the file when there is none. It takes store.lock
// itself, so the caller must not hold it.
func (s *store) ensureEpoch() (string, error) {
	rel, err := s.lockStore(5 * time.Second)
	if err != nil {
		return "", err
	}
	defer rel()
	return s.ensureEpochLocked()
}

// ensureEpochLocked is ensureEpoch for a caller that holds store.lock.
func (s *store) ensureEpochLocked() (string, error) {
	t, err := s.readEpoch()
	if errors.Is(err, errNoEpoch) {
		if t, err = newEpochToken(); err != nil {
			return "", err
		}
		if err := s.writeEpoch(t); err != nil {
			return "", err
		}
		return t, nil
	}
	return t, err
}

// --- locks ------------------------------------------------------------------------

// lockSet releases the locks it holds in the reverse of the order they were taken.
type lockSet struct{ rel []func() }

func (l *lockSet) add(f func()) { l.rel = append(l.rel, f) }
func (l *lockSet) release() {
	for i := len(l.rel) - 1; i >= 0; i-- {
		l.rel[i]()
	}
	l.rel = nil
}

// busyError is errLocked with the name of what is busy.
type busyError struct{ what string }

func (e *busyError) Error() string {
	return "another af-ssh-helper is working on " + e.what + "; try again in a moment"
}
func (e *busyError) Is(target error) bool { return target == errLocked }

func busyMsg(err error, what string) error {
	if errors.Is(err, errLocked) {
		return &busyError{what: what}
	}
	return err
}

// lockOriginFile takes origin.lock of an address (the second lock).
func (s *store) lockOriginFile(origin string, wait time.Duration) (func(), error) {
	rel, err := s.lock(s.originDir(origin), "origin.lock", wait)
	return rel, busyMsg(err, origin)
}

// lockSlot takes a slot's own login.lock (the third lock). For the primary it is the lock 0.1.x
// takes too.
func (s *store) lockSlot(sd slotDir, wait time.Duration) (func(), error) {
	rel, err := s.lock(sd.dir, "login.lock", wait)
	return rel, busyMsg(err, sd.dir)
}

// lockKnownHosts takes known_hosts.lock (the last lock).
func (s *store) lockKnownHosts(wait time.Duration) (func(), error) {
	if err := s.ensureDirs(""); err != nil {
		return nil, err
	}
	return s.lock(s.root, "known_hosts.lock", wait)
}

// lockChain takes store.lock, origin.lock, the slot's lock (when sd is not nil) and known_hosts.lock
// (when kh), in that order.
func (s *store) lockChain(origin string, sd *slotDir, kh bool, wait time.Duration) (*lockSet, error) {
	ls := &lockSet{}
	fail := func(err error) (*lockSet, error) { ls.release(); return nil, err }
	rel, err := s.lockStore(wait)
	if err != nil {
		return fail(err)
	}
	ls.add(rel)
	if err := s.ensureDirs(origin); err != nil {
		return fail(err)
	}
	if rel, err = s.lockOriginFile(origin, wait); err != nil {
		return fail(err)
	}
	ls.add(rel)
	if sd != nil {
		if rel, err = s.lockSlot(*sd, wait); err != nil {
			return fail(err)
		}
		ls.add(rel)
	}
	if kh {
		if rel, err = s.lockKnownHosts(wait); err != nil {
			return fail(err)
		}
		ls.add(rel)
	}
	return ls, nil
}

// --- owner lines in known_hosts -----------------------------------------------------

// owner is the binding an alias belongs to, recorded as a comment line that ssh and the 0.1.x
// parser ignore: "# af-ssh-helper owner <alias> <origin> <membership id>".
type owner struct{ origin, membership string }

const ownerPrefix = "# af-ssh-helper owner "

func ownerLine(alias string, o owner) string {
	return ownerPrefix + alias + " " + o.origin + " " + o.membership
}

// parseOwners reads the owner lines. Two lines for one alias, or one that does not parse, is an
// error: an owner that cannot be read exactly is not an owner.
func parseOwners(lines []string) (map[string]owner, error) {
	out := map[string]owner{}
	for _, l := range lines {
		rest, ok := strings.CutPrefix(l, ownerPrefix)
		if !ok {
			continue
		}
		f := strings.Fields(rest)
		if len(f) != 3 || !plainKnownHostName(f[0]) || checkOrigin(f[1]) != nil || !membershipRE.MatchString(f[2]) {
			return nil, fmt.Errorf("known_hosts has an owner line that cannot be read (%s); fix it by hand", truncate(printable([]byte(l)), 40))
		}
		if _, dup := out[f[0]]; dup {
			return nil, fmt.Errorf("known_hosts has more than one owner line for %s; fix it by hand", f[0])
		}
		out[f[0]] = owner{origin: f[1], membership: f[2]}
	}
	return out, nil
}

func dropOwner(lines []string, alias string) []string {
	var out []string
	for _, l := range lines {
		if strings.HasPrefix(l, ownerPrefix+alias+" ") {
			continue
		}
		out = append(out, l)
	}
	return out
}

// writeKnownLocked writes the file; the caller holds known_hosts.lock.
func (s *store) writeKnownLocked(lines []string) error {
	out := []byte(strings.Join(lines, "\n") + "\n")
	if len(out) > maxPrivateFile {
		return fmt.Errorf("%s would grow past %d bytes; remove old entries by hand first", s.knownHostsPath(), maxPrivateFile)
	}
	return writeSecret(s.knownHostsPath(), out)
}

// readOwners reads the owner lines of known_hosts (none when the file does not exist).
func (s *store) readOwners() (map[string]owner, error) {
	lines, _, _, err := s.pinnedLines("")
	if err != nil {
		return nil, err
	}
	return parseOwners(lines)
}

// setOwnerLocked writes the owner line of an alias, and a pin with it when pinKey is not empty
// (expectOld as in pin). The caller holds known_hosts.lock.
func (s *store) setOwnerLocked(alias string, o owner, pinKey string, expectOld *string) error {
	lines, old, has, err := s.pinnedLines(alias)
	if err != nil {
		return err
	}
	if _, err := parseOwners(lines); err != nil {
		return err
	}
	if pinKey != "" {
		switch {
		case expectOld == nil && has:
			return errAlreadyPinned
		case expectOld != nil && (!has || old != *expectOld):
			return errPinChanged
		}
		lines = dropAlias(lines, alias)
		lines = append(lines, alias+" "+pinKey)
	}
	lines = append(dropOwner(lines, alias), ownerLine(alias, o))
	return s.writeKnownLocked(lines)
}

// --- views: what a slot holds and whether it may be used -----------------------------------

type slotState int

const (
	stEmpty       slotState = iota // nothing but lock files and slot.json
	stDevice                       // a record (usable or not: see problem)
	stOrphan                       // a key with no record
	stQuarantined                  // a record in the address's folder that the claim does not allow
)

// view is one slot as `inspectOrigin` sees it.
type view struct {
	origin  string
	slot    slotDir
	state   slotState
	rec     device
	recErr  error // device.json exists and cannot be used
	meta    *slotMeta
	keyFP   string // fingerprint computed from the key file, "" when it cannot be read
	usable  bool
	problem string   // why a device is not used, on one line
	fix     []string // the arguments of the command that fixes problem; nil when there is none
}

// originSet is everything the helper knows about one address.
type originSet struct {
	origin    string
	dir       string
	views     []view
	claim     *originClaim
	claimErr  error
	owners    map[string]owner
	ownersErr error
}

func (v view) hasRecord() bool { return v.state == stDevice || v.state == stQuarantined }

// primary returns the address's primary view.
func (o *originSet) primary() *view {
	for i := range o.views {
		if o.views[i].slot.primary {
			return &o.views[i]
		}
	}
	return nil
}

func (o *originSet) byMembership(m string) *view {
	for i := range o.views {
		if o.views[i].hasRecord() && o.views[i].rec.Membership == m && m != "" {
			return &o.views[i]
		}
	}
	return nil
}

// bySlug finds a device by the slug it was created under or by its current label.
func (o *originSet) bySlug(slug string) *view {
	for i := range o.views {
		v := &o.views[i]
		if v.hasRecord() && v.rec.Membership != "" && (v.rec.Slot == slug || v.rec.Tenant == slug) {
			return v
		}
	}
	return nil
}

func (o *originSet) devices() []*view {
	var out []*view
	for i := range o.views {
		if o.views[i].hasRecord() {
			out = append(out, &o.views[i])
		}
	}
	return out
}

func (s *store) keyFingerprint(sd slotDir) (string, bool) {
	data, err := s.readPrivate(sd.keyPath())
	if errors.Is(err, fs.ErrNotExist) {
		return "", false
	}
	if err != nil {
		return "", true
	}
	priv, _, err := parseKeyFile(data)
	if err != nil {
		return "", true
	}
	return fingerprintOf(sshKeyBlob("ssh-ed25519", priv.Public().(ed25519.PublicKey))), true
}

func (s *store) inspectSlot(sd slotDir, claim *originClaim, claimErr error, owners map[string]owner, ownersErr error) view {
	v := view{origin: sd.origin, slot: sd}
	if !sd.primary {
		meta, merr := s.readSlotMeta(sd)
		v.meta = meta
		if merr != nil {
			v.problem = merr.Error()
		}
	}
	rec, err := s.loadRecord(sd)
	switch {
	case errors.Is(err, errNotSignedIn):
		if fp, has := s.keyFingerprint(sd); has {
			v.state, v.keyFP = stOrphan, fp
		}
		return v
	case err != nil:
		v.state, v.recErr, v.problem = stDevice, err, err.Error()
		v.keyFP, _ = s.keyFingerprint(sd)
		return v
	}
	v.state, v.rec = stDevice, rec
	v.keyFP, _ = s.keyFingerprint(sd)
	ownerNames := func() bool {
		o, ok := owners[rec.Alias]
		return ok && o.origin == rec.Origin && o.membership == rec.Membership
	}
	switch {
	case claimErr != nil && sd.primary:
		v.problem = claimErr.Error()
	case ownersErr != nil:
		v.problem = ownersErr.Error()
	case sd.primary && rec.Membership == "":
		_, hasOwner := owners[rec.Alias]
		switch {
		case claim != nil:
			v.state, v.problem = stQuarantined, "a device without a label next to a claim for another device (made by an older helper); log out of it"
			v.fix = []string{"logout", rec.Origin, "--fingerprint", rec.Fingerprint}
			if v.keyFP != "" {
				v.fix[3] = v.keyFP
			}
		case hasOwner:
			v.problem = "this device has no label but its alias has an owner"
			v.fix = []string{"trust", rec.Origin}
		default:
			v.usable = true // a legacy device, used as 0.1.x used it
		}
	case sd.primary:
		switch {
		case claim != nil && claim.PrimaryMembership != rec.Membership:
			v.state, v.problem = stQuarantined, "this device is not the one the address's claim names; log out of it"
			v.fix = []string{"logout", rec.Origin, "--fingerprint", rec.Fingerprint}
			if v.keyFP != "" {
				v.fix[3] = v.keyFP
			}
		case claim == nil:
			v.problem = "the address has no claim for this device yet"
			v.fix = []string{"trust", rec.Origin, "--tenant", rec.Slot}
		case !ownerNames():
			v.problem = "the alias has no owner line for this device"
			v.fix = []string{"trust", rec.Origin, "--tenant", rec.Slot}
		default:
			v.usable = true
		}
	default:
		switch {
		case v.problem != "":
		case v.meta == nil || v.meta.Origin != rec.Origin || v.meta.Membership != rec.Membership || v.meta.Slug != rec.Slot:
			v.problem = "the tenant folder does not name this device (slot.json); log out of it and sign in again"
			v.fix = []string{"logout", rec.Origin, "--tenant", rec.Slot}
		case !ownerNames():
			v.problem = "the alias has no owner line for this device"
			v.fix = []string{"trust", rec.Origin, "--tenant", rec.Slot}
		default:
			v.usable = true
		}
	}
	return v
}

// inspectOrigin reads every slot of an address.
func (s *store) inspectOrigin(origin string) originSet {
	return s.inspectDir(origin, s.originDir(origin))
}

func (s *store) inspectDir(origin, dir string) originSet {
	o := originSet{origin: origin, dir: dir}
	o.owners, o.ownersErr = s.readOwners()
	if origin != "" {
		o.claim, o.claimErr = s.readClaim(origin)
	}
	prim := slotDir{origin: origin, dir: dir, primary: true}
	if origin == "" || s.checkChain(dir) == nil {
		o.views = append(o.views, s.inspectSlot(prim, o.claim, o.claimErr, o.owners, o.ownersErr))
	}
	tdir := filepath.Join(dir, "tenants")
	if s.checkChain(tdir) == nil {
		ents, _ := os.ReadDir(tdir)
		for _, e := range ents {
			if !e.IsDir() {
				continue
			}
			sd := slotDir{origin: origin, dir: filepath.Join(tdir, e.Name())}
			if s.checkChain(sd.dir) != nil {
				continue
			}
			o.views = append(o.views, s.inspectSlot(sd, o.claim, o.claimErr, o.owners, o.ownersErr))
		}
	}
	return o
}

// originOfFolder names an address from what its folder holds: the primary's record, or a tenant's.
func (s *store) originOfFolder(dir string) string {
	if o, err := s.originOfDir(dir); err == nil && o != "" {
		return o
	}
	ents, _ := os.ReadDir(filepath.Join(dir, "tenants"))
	for _, e := range ents {
		if m, _ := s.readSlotMeta(slotDir{dir: filepath.Join(dir, "tenants", e.Name())}); m != nil {
			return m.Origin
		}
	}
	return ""
}

// inspectAll reads every address folder, sorted by name.
func (s *store) inspectAll() ([]originSet, error) {
	dirs, err := s.originDirs()
	if err != nil {
		return nil, err
	}
	sort.Strings(dirs)
	var out []originSet
	for _, d := range dirs {
		o := s.inspectDir(s.originOfFolder(d), d)
		if len(o.views) > 0 {
			out = append(out, o)
		}
	}
	return out, nil
}

// originsWithDevices lists the addresses that hold a device (a record), sorted.
func (s *store) originsWithDevices() ([]string, error) {
	all, err := s.inspectAll()
	if err != nil {
		return nil, err
	}
	var out []string
	for _, o := range all {
		if o.origin != "" && len(o.devices()) > 0 {
			out = append(out, o.origin)
		}
	}
	sort.Strings(out)
	return out, nil
}

// isPrimary says whether a record was read from (or belongs in) the address's own folder.
func (d device) isPrimary(s *store) bool { return d.dir == "" || d.dir == s.originDir(d.Origin) }
