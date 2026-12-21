package app

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/hellwand/tasmofleet/internal/backup"
)

// ownDecoderName is the file in the data folder a person puts a decode-config of their own into (#1777). It is used
// instead of the built-in one, so a new Tasmota version need not wait for a release of TasmoFleet. There is no upload in
// the web UI on purpose: it would let every admin account run any program here. Who can write the data folder already
// has the database and its key.
const ownDecoderName = "decode-config"

// setupDecoder finds out which decode-config is usable and which version it is: the person's own file in the data
// folder first, else the one of DecoderPath (built into the image). An empty DecoderPath turns decoding off, for both.
func (a *runtime) setupDecoder(ctx context.Context) error {
	builtIn := a.cfg.DecoderPath
	if builtIn == "" {
		return nil
	}
	tmp := filepath.Join(a.cfg.DataDir, "tmp")
	if err := os.MkdirAll(tmp, 0o700); err != nil {
		return fmt.Errorf("decoder temp dir: %w", err)
	}
	try := func(path string) (*backup.ExecDecoder, string, error) {
		d := backup.NewExecDecoder(path, tmp)
		v, err := d.Version(ctx)
		return d, v, err
	}

	own, err := filepath.Abs(filepath.Join(a.cfg.DataDir, ownDecoderName)) // the decoder runs in a folder of its own
	if err != nil {
		return fmt.Errorf("decoder path: %w", err)
	}
	switch why, err := decoderFileProblem(own); {
	case errors.Is(err, fs.ErrNotExist): // the usual case: none
	case why != "":
		a.decoderProblem = why
		a.log.Warn("the decode-config in the data folder cannot be used", "path", own, "why", why, "err", err)
	default:
		d, v, err := try(own)
		if err != nil {
			a.decoderProblem = "it does not run here (is it for another processor architecture?)"
			if errors.Is(err, fs.ErrPermission) {
				a.decoderProblem = "TasmoFleet may not run it (chmod 755)"
			}
			a.log.Warn("the decode-config in the data folder cannot be used", "path", own, "why", a.decoderProblem, "err", err)
			break
		}
		a.decoder, a.dec, a.decoderOwn = v, d, true
		a.log.Info("using the decode-config in the data folder instead of the built-in one", "path", own, "version", v)
		// A file put there once stays there: say so when a later TasmoFleet brings a newer one.
		_, bv, err := try(builtIn)
		if c, ok := backup.CompareVersions(bv, v); err == nil && ok && c > 0 {
			a.decoderProblem = "the built-in version " + bv + " is newer; remove your file to use it"
			a.log.Warn("the built-in decode-config is newer than the one in the data folder; remove the file to use it", "path", own, "version", v, "built_in", bv)
		}
		return nil
	}

	if _, err := os.Stat(builtIn); err != nil {
		a.log.Info("decode-config not found; backups keep the raw dump only", "path", builtIn)
		return nil //nolint:nilerr // a missing decoder is optional, not an error
	}
	d, v, err := try(builtIn)
	if err != nil {
		a.log.Warn("decode-config is not usable; backups keep the raw dump only", "path", builtIn, "err", err)
		return nil //nolint:nilerr // as above
	}
	a.decoder, a.dec = v, d
	return nil
}

// decoderFileProblem says why the file at path cannot be a program, "" when it can. err wraps fs.ErrNotExist when
// there is none.
func decoderFileProblem(path string) (why string, err error) {
	st, err := os.Stat(path)
	switch {
	case err != nil:
		return "it cannot be read", err
	case !st.Mode().IsRegular():
		return "it is not a file", nil
	case st.Mode().Perm()&0o111 == 0:
		return "it is not executable (chmod 755)", nil
	}
	return "", nil
}
