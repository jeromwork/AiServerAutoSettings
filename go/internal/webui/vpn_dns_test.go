package webui

import (
	"context"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"remoteagents/internal/api/fake"
)

type dnsAct struct {
	fake.Actions
	got []bool
}

func (a *dnsAct) ConfigSetVPNDNS(ctx context.Context, on bool) error {
	a.got = append(a.got, on)
	return nil
}

func TestVPNDNSEndpoint(t *testing.T) {
	act := &dnsAct{}
	u, err := New(act, &fake.Logger{}, "")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	if err := u.Start(ctx); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(cancel)
	post := func(v string) (int, string) {
		resp, err := http.PostForm("http://127.0.0.1:"+itoa(u.Port())+"/api/vpn/dns?t="+u.Token(), url.Values{"on": {v}})
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b)
	}
	if code, b := post("1"); code != 200 || !strings.Contains(b, `"ok":true`) {
		t.Fatalf("on=1: %d %s", code, b)
	}
	if code, _ := post("0"); code != 200 {
		t.Fatalf("on=0: %d", code)
	}
	if code, _ := post("2"); code != 400 {
		t.Fatalf("on=2 должен быть 400, получен %d", code)
	}
	if len(act.got) != 2 || !act.got[0] || act.got[1] {
		t.Fatalf("вызовы: %v", act.got)
	}
}
