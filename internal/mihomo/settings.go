package mihomo

import (
	"context"
	"errors"
	"net/http"
)

// VerifySettings checks the effective listener state. A successful PUT /configs
// alone does not mean that the OS allowed a requested TUN or mixed listener.
func (c *Client) VerifySettings(ctx context.Context, mixed int, tun bool) error {
	var j struct {
		Mixed    int    `json:"mixed-port"`
		AllowLAN bool   `json:"allow-lan"`
		Mode     string `json:"mode"`
		Tun      struct {
			Enable bool `json:"enable"`
		} `json:"tun"`
	}
	if err := c.request(ctx, http.MethodGet, "/configs", nil, &j); err != nil {
		return err
	}
	if j.Mixed != mixed || j.AllowLAN || j.Mode != "rule" || j.Tun.Enable != tun {
		return errors.New("mihomo: effective proxy port, rule mode, LAN or TUN settings differ; check ports and TUN privileges")
	}
	return nil
}
