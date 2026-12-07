package invitehttp

import (
	"context"
	"strconv"

	"github.com/dujiao-next/internal/modules/telegram/invite/application/channelmap"
	"github.com/dujiao-next/internal/platform/http/response"
	"github.com/gin-gonic/gin"
)

type ChannelSettings interface {
	Current(context.Context, uint64, uint64) (channelmap.Mapping, error)
	Configure(context.Context, uint64, uint64, uint64, []channelmap.Channel) (channelmap.Mapping, error)
}

func (h *BotAdmin) WithChannels(settings ChannelSettings) *BotAdmin {
	h.channels = settings
	return h
}

type channelEntry struct {
	ChatID int64  `json:"chat_id"`
	BotID  uint64 `json:"bot_id"`
}

func channelPair(c *gin.Context) (uint64, uint64, bool) {
	p, pe := strconv.ParseUint(c.Param("product_id"), 10, 64)
	s, se := strconv.ParseUint(c.Param("sku_id"), 10, 64)
	return p, s, pe == nil && se == nil && p > 0 && s > 0 && p < 1<<52 && s < 1<<52
}

func mappingResult(product, sku uint64, m channelmap.Mapping) gin.H {
	items := make([]channelEntry, 0, len(m.Channels))
	for _, item := range m.Channels {
		items = append(items, channelEntry{ChatID: item.ChatID, BotID: item.BotID})
	}
	return gin.H{"product_id": product, "sku_id": sku, "version": m.Version, "channels": items}
}

func (h *BotAdmin) CurrentChannels(c *gin.Context) {
	if !h.allowed(c, "telegram.channel.read") {
		return
	}
	product, sku, ok := channelPair(c)
	if !ok || h.channels == nil {
		bad(c)
		return
	}
	m, err := h.channels.Current(c.Request.Context(), product, sku)
	if err != nil {
		bad(c)
		return
	}
	response.Success(c, mappingResult(product, sku, m))
}

func (h *BotAdmin) ConfigureChannels(c *gin.Context) {
	if !h.allowed(c, "telegram.channel.write") {
		return
	}
	product, sku, ok := channelPair(c)
	var r struct {
		Version  *uint64        `json:"version"`
		Channels []channelEntry `json:"channels"`
	}
	if !ok || h.channels == nil || !decode(c, &r) || r.Version == nil || *r.Version >= (1<<52)-1 ||
		len(r.Channels) == 0 || len(r.Channels) > channelmap.MaxChannels {
		bad(c)
		return
	}
	items := make([]channelmap.Channel, 0, len(r.Channels))
	for _, item := range r.Channels {
		items = append(items, channelmap.Channel{ChatID: item.ChatID, BotID: item.BotID})
	}
	m, err := h.channels.Configure(c.Request.Context(), product, sku, *r.Version, items)
	if err != nil {
		bad(c)
		return
	}
	response.Success(c, mappingResult(product, sku, m))
}
