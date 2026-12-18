package server

import (
	"strings"

	"slc/internal/proto"
)

// price is USD per million tokens, API list prices. Used for the "≈$"
// estimate and as weights when splitting the provider's percent between
// devices, so only the ratios really matter.
type price struct {
	In, Out, CacheRead, CacheW5m, CacheW1h float64
}

// Matched in order, by substring of the model id.
var prices = []struct {
	match string
	p     price
}{
	{"opus", price{5, 25, 0.5, 6.25, 10}},
	{"sonnet", price{3, 15, 0.3, 3.75, 6}},
	{"haiku", price{1, 5, 0.1, 1.25, 2}},
	{"mini", price{0.25, 2, 0.025, 0.25, 0.25}},
	{"nano", price{0.05, 0.4, 0.005, 0.05, 0.05}},
	{"gpt", price{1.25, 10, 0.125, 1.25, 1.25}},
	{"codex", price{1.25, 10, 0.125, 1.25, 1.25}},
}

var defaultPrice = map[string]price{
	"claude": {5, 25, 0.5, 6.25, 10},
	"codex":  {1.25, 10, 0.125, 1.25, 1.25},
}

func priceFor(tool, model string) price {
	m := strings.ToLower(model)
	for _, p := range prices {
		if strings.Contains(m, p.match) {
			return p.p
		}
	}
	return defaultPrice[tool]
}

func eventCost(e *proto.Event) float64 {
	p := priceFor(e.Tool, e.Model)
	return (float64(e.Input)*p.In + float64(e.Output)*p.Out + float64(e.CacheRead)*p.CacheRead +
		float64(e.CacheW5m)*p.CacheW5m + float64(e.CacheW1h)*p.CacheW1h) / 1e6
}
