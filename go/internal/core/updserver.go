package core

import (
	"context"
	"errors"
	"net"
	"net/http"
	"time"

	"remoteagents/internal/update"
)

// serverReleaseAddr — ra-lab на сервере (только 127.0.0.1, наружу не открыт); ПК доходит до него через ssh-канал.
const serverReleaseAddr = "127.0.0.1:8199"

func (c *core) channelUp() bool {
	ch := c.getCh()
	return ch != nil && ch.State().State == "up"
}

// serverDial: соединение с ra-lab сервера поверх канала; больше никуда.
func (c *core) serverDial(ctx context.Context, network, addr string) (net.Conn, error) {
	ch := c.getCh()
	if ch == nil {
		return nil, errors.New("канал не создан")
	}
	if network != "tcp" || addr != serverReleaseAddr {
		return nil, errors.New("только " + serverReleaseAddr + " на сервере")
	}
	return ch.DialContext(ctx, network, addr)
}

// serverSource — источник обновления «наш сервер через канал» (раньше GitHub).
func (c *core) serverSource() *update.ServerSource {
	return &update.ServerSource{
		Base:  update.ServerReleaseBase(serverReleaseAddr, c.updateChannel()),
		Dial:  c.serverDial,
		Ready: c.channelUp,
	}
}

// singboxServerSource — тот же путь для архива sing-box; nil, пока канал не up.
func (c *core) singboxServerSource() (*http.Client, string) {
	if !c.channelUp() {
		return nil, ""
	}
	return &http.Client{
		Transport: &http.Transport{DialContext: c.serverDial, ResponseHeaderTimeout: 15 * time.Second},
		Timeout:   10 * time.Minute, // timer-ok: A дедлайн одной операции
	}, update.ServerReleaseBase(serverReleaseAddr, c.updateChannel())
}
