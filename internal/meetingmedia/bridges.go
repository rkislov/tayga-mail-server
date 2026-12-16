// SPDX-License-Identifier: Apache-2.0
package meetingmedia

const BridgesHeader = "X-Tayga-Media-Bridges"

type Bridges struct {
	StageSize    int      `json:"stage_size"`
	BridgeOrigin string   `json:"bridge_origin"`
	Bridges      []string `json:"bridges"`
}

func (c Client) WithBridges(b *Bridges) Client {
	c.bridges = b
	return c
}
