package web

import (
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"github.com/a-h/templ"

	"github.com/hellwand/tasmofleet/internal/backup"
	"github.com/hellwand/tasmofleet/internal/model"
	"github.com/hellwand/tasmofleet/internal/restore"
	"github.com/hellwand/tasmofleet/internal/store"
	"github.com/hellwand/tasmofleet/internal/web/ui"
)

// The restore pages (design v2 screen "restore", WP P10): the confirmation with what will
// change, then the progress of the job in four steps, ending done or failed.

// restoreConfirmView is the confirmation of a restore.
type restoreConfirmView struct {
	Sub        string // "Living Room Ceiling Light · backup from 22 Oct 2026, 09:41 · Before update · Tasmota 14.2.0 · 4.1 KiB"
	Error      string
	Missing    bool // the acknowledgement was not ticked
	Refused    bool // the live checks refuse this restore: no form
	HasPreview bool
	Changes    []ui.DiffRow // Old = now on the device, New = after the restore
	Risks      []string     // risks the admin may accept (the live checks' detail): warn banners
	Warnings   []string     // what the restore will do that can hurt: danger banners
	Action     string
	CSRF       string
	Hidden     []ui.KVRow // the risk flags the form carries (the family flag is a box, not a hidden field)
	CancelHref string
	// The decision (#1128): three consequences, one line about the undo, the transport details in a closed fold, one
	// box for everything the banners say and a second box only when the chip family could not be checked.
	Consequences  []string
	Undo          string
	Broker        string   // over MQTT: who else the broker hands the configuration to (a disclosure, so never in the fold)
	More          []string // the fold: how the restore reaches the device, what crosses the network, files
	ConfirmTicked bool     // a refused post keeps the box it had ticked
	NeedFamily    bool     // the second box exists
	FamilyLabel   string
	FamilyTicked  bool
	FamilyMissing bool // the post refused for the family box alone: it is the one to tick
	// Files (#324)
	Files     *filesCard // the backup's files; nil when it has none to show
	FilesWarn string     // files exist in the backup but this restore does not write them

	OlderDecoder bool // a side of the preview was made by an older decoder, so its values may be off
}

// restoreAck is the one acknowledgement of a restore (#1128). The risks the live checks found are named in the banners
// above it, and this tick covers them; only the chip family has a second box of its own.
const restoreAck = "Replace the settings and restart"

// restoreLeaveNote tells a person who waits that they may go; the job goes on and is listed on the device's Backups tab.
const restoreLeaveNote = "You can leave this page; the job continues and is listed on the device's Backups tab."

// Columns is the number of card stacks of the confirmation: the left one holds the preview and the files, and a restore
// with neither gives the one card the whole width.
func (c restoreConfirmView) Columns() int {
	if c.HasPreview || c.Files != nil {
		return 2
	}
	return 1
}

// filesCard is the list of files on the confirmation page.
type filesCard struct {
	Title string
	Rows  []fileRowView
	Foot  string
}

// fileRowView is one line of a file list (confirmation page, progress page).
type fileRowView struct {
	Name       string
	Size       string
	PrivateKey bool
	State      string // badge label; empty on the confirmation page
	Tone       ui.Tone
	Why        string // second line
	Stays      bool   // a file that stays as it is on the device
}

const privateKeyTip = "TLS private key: the content is never shown, the archive is admin only"

// fileRowsOf lists what a plan writes, then the files the backup does not hold.
func fileRowsOf(plan restore.FilesPlan) []fileRowView {
	var rows []fileRowView
	for _, f := range plan.Files {
		rows = append(rows, fileRowView{Name: f.Name(), Size: humanBytes(f.Size), PrivateKey: f.PrivateKey, Why: fileWhy(f.Name())})
	}
	for _, n := range plan.NotStored {
		rows = append(rows, notStoredRow(n))
	}
	return rows
}

func notStoredRow(n backup.ManifestSkip) fileRowView {
	return fileRowView{Name: strings.TrimPrefix(n.Path, "/"), Size: humanBytes(n.Size), PrivateKey: n.PrivateKey, State: "Not in the backup", Tone: ui.ToneNeutral, Stays: true,
		Why: "Not in the backup (" + lowerFirst(strings.Replace(n.Reason, "larger than", "over", 1)) + "): the file on the device stays as it is"}
}

// fileWhy explains the files whose name alone does not say what they are.
func fileWhy(name string) string {
	switch name {
	case "zbdata", "zb", "zbv4":
		return "Zigbee device data"
	}
	return ""
}

// filesPlural words "6 files".
func filesPlural(n int) string { return plural(n, "file") }

// backupSub is the line under the restore title: device, backup date, trigger, firmware, size.
func backupSub(name string, b model.Backup, files int) string {
	parts := []string{name, ui.Stamped{Lead: "backup from ", At: b.TakenAt}.Plain()} // the header's subtitle is plain text
	if t := triggerShort(b.Trigger); t != "" {
		parts = append(parts, t)
	}
	if b.Version != "" {
		parts = append(parts, "Tasmota "+b.Version)
	}
	parts = append(parts, humanBytes(b.Size))
	if files > 0 {
		parts = append(parts, filesPlural(files))
	}
	return strings.Join(parts, " · ")
}

// restoreConfirmOf turns the checked restore (confirmPage) into the page's view.
func restoreConfirmOf(v view, p confirmPage) restoreConfirmView {
	c := restoreConfirmView{Sub: backupSub(p.Device.Name, p.Backup, len(p.Files.Files)), Refused: p.Refused, HasPreview: p.HasPreview, OlderDecoder: p.OlderDecoder,
		Action: fmt.Sprintf("%s/backups/%d/restore", v.Base, p.Backup.ID), CSRF: v.CSRF,
		CancelHref: fmt.Sprintf("%s/devices/%d/backups", v.Base, p.Device.ID)}
	if p.Error == needConfirm {
		c.Missing = true
	} else {
		c.Error = p.Error
	}
	for _, r := range p.Rows {
		row := ui.DiffRow{Key: r.Path, Old: r.Old, New: r.New, Changed: true}
		switch {
		case r.Secret:
			row.Old, row.New = "secret (not shown)", "secret value changed (not shown)"
		case r.Hidden:
			row.Old, row.New = "text (visible to admins only)", "text changed (visible to admins only)"
		case r.Added:
			row.Old = "(absent)"
		case r.Removed:
			row.New = "(removed)"
		}
		c.Changes = append(c.Changes, row)
	}
	c.ConfirmTicked, c.NeedFamily, c.FamilyTicked, c.FamilyMissing = p.ConfirmTicked, p.NeedFamily, p.FamilyTicked, p.FamilyMissing
	// A refused post without the confirm box also leaves the family box unticked when there is one: it comes first on the
	// page, so it is the one the focus goes to, and it says so (#1128).
	c.FamilyMissing = c.FamilyMissing || (c.Missing && c.NeedFamily && !c.FamilyTicked)
	creds := "Old credentials come back: the Wi-Fi, MQTT and web passwords in the backup replace the current ones."
	how := creds + " The upload is plain HTTP on your device network."
	if p.ViaMQTT {
		// #607: MQTT first. The broker hands the configuration to every subscriber of the device's topics (T18: the
		// confirmation carries no broker ACL notice because it says this itself, in plain sight). The files go the same
		// way where the firmware takes them there (#1066), else over HTTP; only the run finds out which.
		c.Broker = "The configuration travels over your MQTT broker, which also delivers it to every client subscribed to this device's topics, and without a broker ACL that is every client of the broker."
		how = creds
		switch {
		case p.Files.Restores() && p.Files.OverMQTT:
			c.Broker = "The configuration, and with it the files that go over MQTT, travels over your MQTT broker, which also delivers it to every client subscribed to this device's topics, and without a broker ACL that is every client of the broker."
			how += " Its files go over MQTT when the firmware takes files there (built with USE_UFILESYS_MQTT)"
			if p.Files.NoHTTP == "" {
				how += ", otherwise over plain HTTP on your device network."
			} else {
				how += "; otherwise only the settings are restored, because HTTP cannot carry the files right now."
			}
		case p.Files.Restores():
			how += " Its files go over plain HTTP on your device network."
		}
	}
	if path := sentence(p.PathNote); path != "" {
		c.More = append(c.More, path)
	}
	c.More = append(c.More, how, "The device restarts and its relays switch off for a few seconds. Afterwards TasmoFleet reads the settings back and compares them with the backup.")
	if p.Detail != "" {
		c.Risks = append(c.Risks, sentence(p.Detail))
	}
	if p.MACUnknown {
		chip := "chip family unknown"
		if p.LiveChip != "" {
			chip = "chip " + p.LiveChip
		}
		c.Warnings = append(c.Warnings, fmt.Sprintf("The inventory has no MAC for %s. Device at %s reports MAC %s, %s — this will be recorded as its identity. Check that this is the right device.", p.Device.Name, p.LiveAddr, p.LiveMAC, chip))
		c.Hidden = append(c.Hidden, ui.KVRow{Key: "expect_mac", Value: p.LiveMAC})
	}
	if p.Secrets {
		c.Warnings = append(c.Warnings, "Secret values differ between the backup and the current configuration; they will be replaced.")
	}
	if p.WifiChange {
		c.Warnings = append(c.Warnings, "The Wi-Fi or network settings differ. If the backup holds settings the device cannot use, it may not rejoin the network and will have to be recovered on site.")
	}
	if p.NeedMajor {
		c.Hidden = append(c.Hidden, ui.KVRow{Key: "major_ok", Value: "1"})
	}
	if p.NeedFamily {
		c.FamilyLabel = "The backup belongs to the same chip family as " + p.Device.Name
	}
	if p.NeedLockout {
		c.Hidden = append(c.Hidden, ui.KVRow{Key: "lockout_ok", Value: "1"})
	}
	c.Consequences = []string{"Restarts the device", "Replaces its settings", "Brings back the Wi-Fi, MQTT and web passwords of that time"}
	c.Undo = "Backed up first, so you can undo this."
	c.Hidden = append(c.Hidden, ui.KVRow{Key: "files", Value: strconv.Itoa(confirmedFiles(p.Files))})
	if p.Files.Why != "" {
		c.FilesWarn = sentence(p.Files.Why) // also without a list (a damaged archive has none)
	}
	if n := len(p.Files.Files); n > 0 {
		stored := fmt.Sprintf("%s, %s", filesPlural(n), humanBytes(p.Files.Bytes))
		card := &filesCard{Rows: fileRowsOf(p.Files)}
		if p.Files.Restores() {
			card.Title = "Files written first (" + stored + ")"
			card.Foot = "Files first, then the settings, one restart. Files of the same name are replaced. Nothing on the device is deleted: files that are not in the backup stay as they are."
			c.Consequences = append(c.Consequences, "Writes "+filesPlural(n)+" first")
			c.More = append(c.More, "The backup taken first also holds the device's files, so you can undo this (a file that backup cannot hold is not overwritten, and files the device did not have before stay on it after a rollback).")
		} else {
			card.Title = "Files in this backup (" + stored + "): not restored"
			card.Foot = "Nothing on the device is deleted or changed."
		}
		c.Files = card
	} else if p.Files.Note != "" {
		c.More = append(c.More, "This backup holds no files ("+p.Files.Note+").")
	}
	return c
}

func (h *handler) renderConfirm(w http.ResponseWriter, r *http.Request, status int, p confirmPage) {
	v := h.view(r, "Restore backup", "device", nil)
	v.Crumbs = []ui.Crumb{{Label: p.Device.Name, Path: devPath(p.Device.ID, "")}, {Label: "Restore"}}
	c := restoreConfirmOf(v, p)
	h.show(w, r, status, "restore_confirm", v, restoreConfirm(c))
}

// restoreStepView is one step of the progress list.
type restoreStepView struct {
	N             int
	Label, Detail string
	// Stamp, when its instant is set, is the detail as a sentence with a time element in it (Detail is then its
	// plain text).
	Stamp ui.Stamped
	State string // done, active, failed or todo
}

// Mark is what the step's circle shows.
func (s restoreStepView) Mark() string {
	switch s.State {
	case "done":
		return "✓"
	case "failed":
		return "✕"
	case "active":
		return "•"
	}
	return fmt.Sprint(s.N)
}

// restoreJobView is the progress page of a restore or a replace, and its polled fragment.
type restoreJobView struct {
	Title, Sub   string
	StatusURL    string // polled while the job runs
	Running      bool
	Done, Failed bool
	Banner       ui.Stamped // after "Restore finished." / "Restore failed."; its lead starts with a space
	Lead         string
	// Restoring is the accent banner's lead while a restore (not a replace) runs: "Restoring Kitchen Light…". A replace
	// job keeps its own words and has none.
	Restoring    string
	Steps        []restoreStepView
	RollbackHref string // restore the backup taken before the restore
	RollbackText string
	RetryHref    string
	BackHref     string
	DeviceHref   string // a finished replace: open the device
	// The files list beside the steps (#324); empty when this process did not run the job or it had no files.
	FilesMeta string // "2 of 6 written"
	FileRows  []fileRowView
}

// restoreJobOf builds the progress view of a job.
func restoreJobOf(base string, p jobPage, target, pre model.Backup, preFiles, targetFiles bool, prog *restore.FilesProgress) restoreJobView {
	j := p.Job
	replace := j.Kind == store.KindReplace
	v := restoreJobView{Title: "Restore backup", StatusURL: fmt.Sprintf("%s/restores/%d/status", base, j.ID),
		Running: !p.Terminal, Done: j.State == store.RestoreDone, Failed: j.State == store.RestoreFailed,
		BackHref: fmt.Sprintf("%s/devices/%d/backups", base, j.DeviceID)}
	nFiles := 0
	if prog != nil {
		nFiles = len(prog.Files)
	}
	if target.ID != 0 {
		v.Sub = backupSub(p.Device.Name, target, nFiles)
	} else {
		v.Sub = fmt.Sprintf("%s · backup #%d", p.Device.Name, j.BackupID)
	}
	labels := [5]string{"Back up the current state", "Write the files", "Upload the backup to the device", "Restart and wait for the device", "Verify settings and files"}
	if replace {
		v.Title = "Replace device"
		v.Sub = fmt.Sprintf("%s · onto the new device %s", p.Device.Name, j.NewMAC)
		labels = [5]string{"Back up the new device", "Write the files", "Upload the backup to the new device", "Restart and wait for the new device", "Verify settings and files and take over the entry"}
	}
	if v.Running && !replace {
		v.Restoring = "Restoring " + p.Device.Name + "…"
		if p.Device.Name == "" {
			v.Restoring = "Restoring…"
		}
	}
	step := restore.Step(j)
	shown, filesSkipped := 0, false
	for i, l := range labels {
		n := i + 1
		// The files step is left out when the restored backup has no files to write. It is judged from the stored rows
		// (they survive a restart), never hides the step the job is at, and shows when the backup is gone (unknown) or
		// this process holds a file list. A backup whose files the restore leaves alone (files off, no HTTP) still shows
		// it: the stored row cannot tell.
		if n == restore.StepFiles && n != step && target.ID != 0 && !targetFiles && !restore.FilesWritten(j.Detail) && (prog == nil || len(prog.Files) == 0) {
			filesSkipped = true
			continue
		}
		shown++
		if n == restore.StepVerify && filesSkipped {
			l = strings.Replace(l, "settings and files", "settings", 1) // the page says there are no files
		}
		s := restoreStepView{N: shown, Label: l, State: "todo"}
		switch {
		case n < step:
			s.State = "done"
		case n == step && v.Failed:
			s.State, s.Detail = "failed", sentence(j.Detail)
		case n == step && n == restore.StepFiles:
			s.State, s.Detail = "active", upperFirst(j.Detail) // "Writing lib/x.be (3 of 6)"
		case n == step:
			s.State, s.Detail = "active", sentence(j.Detail)
		}
		if s.State == "done" {
			switch n {
			case restore.StepBackup:
				if pre.ID != 0 {
					s.Stamp = ui.Stamped{Lead: "Saved ", At: pre.TakenAt, Tail: " · " + humanBytes(pre.Size)}
					if preFiles {
						s.Stamp.Tail += " and its files"
					}
					if t := backupTriggerText(pre.Trigger, pre.TriggerRef); t != "" {
						s.Stamp.Tail += " · labelled “" + t + "”"
					}
					s.Detail = s.Stamp.Plain()
				}
			case restore.StepFiles:
				s.Detail = filesStepDetail(j, prog)
			case restore.StepUpload:
				if target.ID != 0 {
					s.Detail = humanBytes(target.Size) + " uploaded over " + map[bool]string{true: "MQTT", false: "HTTP"}[j.Transport == model.TransportMQTT]
				}
			case restore.StepRestart:
				s.Detail = "Back online"
			case restore.StepVerify:
				_, rest := restore.SplitDetail(j.Detail)
				s.Detail = sentence(rest)
			}
		}
		v.Steps = append(v.Steps, s)
	}
	what := "Restore"
	if replace {
		what = "Replace"
	}
	switch {
	case v.Done && replace:
		v.Lead = what + " finished."
		v.Banner = ui.Stamped{Lead: " " + p.Device.Name + " now stands for the new device (" + j.NewMAC + ")."}
		if restore.FilesWritten(j.Detail) {
			v.Banner = ui.Stamped{Lead: v.Banner.Lead + " Its files and settings are those from ", At: target.TakenAt, Tail: "."}
		}
		v.DeviceHref = fmt.Sprintf("%s/devices/%d", base, j.DeviceID)
	case v.Done:
		v.Lead = what + " finished."
		withFiles := restore.FilesWritten(j.Detail)
		what := "settings"
		if withFiles {
			what = "settings and files"
		}
		v.Banner = ui.Stamped{Lead: " The device is back online with the " + what + " from ", At: target.TakenAt, Tail: "."}
		if j.Verified {
			v.Banner.Tail += " Verified: the device holds the restored configuration"
			if withFiles && prog != nil {
				v.Banner.Tail += " and all " + filesPlural(prog.Count(restore.FileWritten)+prog.Count(restore.FileSame))
			}
			v.Banner.Tail += "."
		}
	case v.Failed && pre.ID != 0 && (step > restore.StepUpload || restore.FilesChanged(j.Detail)):
		// Only a failure after the upload (or after files were written) may have changed the device;
		// before, the failure text says nothing was changed and there is nothing to roll back.
		v.Lead = what + " failed."
		v.Banner = ui.Stamped{Lead: " The state before was backed up at ", At: pre.TakenAt, Tail: " before anything changed, so you can roll back."}
		if !replace {
			v.RollbackHref = fmt.Sprintf("%s/backups/%d/restore", base, pre.ID)
			v.RollbackText = ui.Stamped{Lead: "Restore the ", At: pre.TakenAt, Tail: " backup"}.Plain() // a button label holds text only
		}
	case v.Failed:
		v.Lead = what + " failed."
		v.Banner = ui.Stamped{Lead: " Nothing was changed on the device."}
	}
	if prog != nil && len(prog.Files) > 0 {
		v.FilesMeta = fmt.Sprintf("%d of %d written", prog.Count(restore.FileWritten)+prog.Count(restore.FileSame), len(prog.Files))
		for _, f := range prog.Files {
			v.FileRows = append(v.FileRows, progressRow(f))
		}
		for _, n := range prog.NotStored {
			r := notStoredRow(n)
			r.Why = "Over 1 MiB: not stored, so the restore leaves the file on the device as it is"
			if !strings.Contains(n.Reason, "1 MiB") {
				r.Why = "Not stored (" + n.Reason + "), so the restore leaves the file on the device as it is"
			}
			v.FileRows = append(v.FileRows, r)
		}
	}
	if v.Failed && !replace {
		v.RetryHref = fmt.Sprintf("%s/backups/%d/restore", base, j.BackupID)
	}
	return v
}

// jobBackups looks up the restored backup and the one taken before the restore (zero when
// gone or not taken yet), and whether each has a files row beside its dump. A failed read only costs the details.
func (h *handler) jobBackups(r *http.Request, j restore.Job) (target, pre model.Backup, preFiles, targetFiles bool) {
	list, err := h.d.Backups.List(r.Context(), j.DeviceID)
	if err != nil {
		h.log.WarnContext(r.Context(), "restore page: backups", "err", err)
		return target, pre, false, false
	}
	for _, b := range list {
		switch b.ID {
		case j.BackupID:
			target = b
		case j.PreBackupID:
			pre = b
		}
	}
	for _, b := range list { // the backup taken before also holds the device's files (they can be put back)
		if b.Kind == model.BackupFiles && pre.ID != 0 && b.TakenAt.Equal(pre.TakenAt) {
			preFiles = true
		}
		if b.Kind == model.BackupFiles && target.ID != 0 && b.TakenAt.Equal(target.TakenAt) {
			targetFiles = true
		}
	}
	return target, pre, preFiles, targetFiles
}

// writeComponent answers with one component (an htmx fragment).
func writeComponent(w http.ResponseWriter, r *http.Request, status int, c templ.Component) error {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	return c.Render(r.Context(), w)
}

// filesStepDetail is the line under the finished files step: what the step did, plus the files the
// backup does not hold. While later steps run the job's Detail holds their status, so the line comes
// from the progress; the stored summary (first line of a finished job's Detail) serves after a restart.
func filesStepDetail(j restore.Job, prog *restore.FilesProgress) string {
	files, _ := restore.SplitDetail(j.Detail)
	if prog != nil && prog.Summary != "" {
		files = prog.Summary
	}
	if files == "" {
		if j.State == store.RestoreDone {
			return "No files in this backup"
		}
		return ""
	}
	files = upperFirst(files)
	if prog != nil && len(prog.NotStored) > 0 {
		if len(prog.NotStored) == 1 {
			files += " · " + strings.TrimPrefix(prog.NotStored[0].Path, "/") + " is not in the backup and stays as it is"
		} else {
			files += " · " + filesPlural(len(prog.NotStored)) + " are not in the backup and stay as they are"
		}
	}
	return files
}

// confirmedFiles is the number the confirmation form carries: the files this restore writes first,
// 0 when it writes none.
func confirmedFiles(p restore.FilesPlan) int {
	if p.Restores() {
		return len(p.Files)
	}
	return 0
}

// progressRow is a file of the files step with its state.
func progressRow(f restore.FileProgress) fileRowView {
	r := fileRowView{Name: f.Name(), Size: humanBytes(f.Size), PrivateKey: f.PrivateKey, Why: fileWhy(f.Name())}
	switch f.State {
	case restore.FileWriting:
		r.State, r.Tone = "Writing", ui.ToneAccent
	case restore.FileWritten:
		r.State, r.Tone = "Written", ui.ToneOK
	case restore.FileSame:
		r.State, r.Tone = "Already the same", ui.ToneNeutral
	case restore.FileSkipped:
		r.State, r.Tone, r.Why = "Skipped", ui.ToneWarn, upperFirst(f.Why)
	case restore.FileFailed:
		r.State, r.Tone = "Failed", ui.ToneDanger
	case restore.FileWaiting:
		r.State, r.Tone = "Waiting", ui.ToneNeutral
	}
	return r
}

// lowerFirst makes the first letter lower case, nothing else ("Over 1 MiB" -> "over 1 MiB").
func lowerFirst(s string) string {
	if s == "" {
		return s
	}
	return strings.ToLower(s[:1]) + s[1:]
}
