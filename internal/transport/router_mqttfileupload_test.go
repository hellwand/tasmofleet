package transport

import (
	"context"
	"errors"
	"testing"

	"github.com/hellwand/tasmofleet/internal/model"
	"github.com/hellwand/tasmofleet/internal/mqttcmd"
)

// upFileMQTT is upMQTT with the file calls of Type 8.
type upFileMQTT struct {
	upMQTT
	path string
	body string
	pws  []string
	err  error
}

func (m *upFileMQTT) DownloadFile(context.Context, model.Device, string, string, int64) ([]byte, error) {
	return nil, errors.New("not used")
}

func (m *upFileMQTT) UploadFile(_ context.Context, _ model.Device, pw, path string, data []byte) error {
	m.path, m.body, m.pws = path, string(data), append(m.pws, pw)
	return m.err
}

// Why (#1066): a file written over MQTT follows the rules of the settings upload: the device usable for a transfer, its
// MQTT settings those of the caller's read, a password it has not refused, and exactly one device on the topic, the
// checked one. Otherwise nothing is published, and in no case does the file go over HTTP on its own. Without the
// check a file with keys in it could be written to a stranger's device.
func TestMQTTUploadFileFollowsTheRulesOfTheSettingsUpload(t *testing.T) {
	usable := Password{Mode: model.MQTTPasswordOwn}
	for _, tc := range []struct {
		name string
		mod  func(g *upRig, up *upFileMQTT, d *model.Device)
		want error // nil: the file is sent
	}{
		{"the checked device, alone on its topic", func(*upRig, *upFileMQTT, *model.Device) {}, nil},
		{"another device answers", func(_ *upRig, up *upFileMQTT, _ *model.Device) { up.mac = "aa:bb:cc:dd:ee:99" }, ErrIdentityChanged},
		{"a second device answers too", func(_ *upRig, up *upFileMQTT, _ *model.Device) { up.extraMAC = "aa:bb:cc:dd:ee:99" }, ErrIdentityChanged},
		{"the topic changed since the read", func(_ *upRig, _ *upFileMQTT, d *model.Device) { d.Topic = "old" }, ErrFilesNotOverMQTT},
		{"pinned to HTTP", nil, ErrFilesNotOverMQTT},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := newUpRig(t, usable)
			up := &upFileMQTT{upMQTT: upMQTT{fakeMQTT: fakeMQTT{reply: `{}`}}}
			g.r.SetMQTT(up)
			snap := g.devs.d
			ctx := t.Context()
			if tc.mod == nil {
				ctx = WithPath(ctx, HTTP)
			} else {
				tc.mod(g, up, &snap)
			}
			err := g.r.MQTTUploadFile(ctx, snap, "/a.be", []byte("body"))
			if g.http.n() != 0 {
				t.Errorf("%d HTTP requests", g.http.n())
			}
			if tc.want == nil {
				if err != nil || up.path != "/a.be" || up.body != "body" || len(up.pws) != 1 || up.pws[0] != "own-secret-pw" {
					t.Fatalf("%v, sent %q %q", err, up.path, up.body)
				}
				return
			}
			if !errors.Is(err, tc.want) || len(up.pws) != 0 {
				t.Fatalf("%v with %d uploads, want %v and none", err, len(up.pws), tc.want)
			}
		})
	}
	// Error 1 marks the password, as for the dump, so that no further transfer sends it.
	g := newUpRig(t, usable)
	g.r.SetMQTT(&upFileMQTT{upMQTT: upMQTT{fakeMQTT: fakeMQTT{reply: `{}`}}, err: mqttcmd.ErrPasswordRefused})
	if err := g.r.MQTTUploadFile(t.Context(), g.devs.d, "/a.be", []byte("x")); !errors.Is(err, mqttcmd.ErrPasswordRefused) || len(g.mk.ids) != 1 {
		t.Fatalf("%v, marked %v", err, g.mk.ids)
	}
}

// Why: a command channel without the upload (MQTT just switched off, or a test fake) has published nothing, which the
// restore must be able to tell: it then writes the files over HTTP.
func TestMQTTUploadFileWithoutAnUploadChannelPublishedNothing(t *testing.T) {
	g, fm := newFileRig(t)
	if err := g.r.MQTTUploadFile(t.Context(), g.devs.d, "/a.be", []byte("x")); !errors.Is(err, ErrFilesNotOverMQTT) || fm.n() != 0 {
		t.Fatalf("%v, published %d", err, fm.n())
	}
}
