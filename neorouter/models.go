package neorouter

import (
	"context"
	"encoding/json"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"
)

const offerTTL = 5 * time.Minute

// Model is an entry of NeoRouter's model list.
type Model struct {
	ID        string         `json:"id"`
	NeoRouter *ModelFacts    `json:"neorouter,omitempty"`
	Raw       map[string]any `json:"-"`
}

// ModelFacts are what only NeoRouter tells about a model.
type ModelFacts struct {
	Decision  bool     `json:"decision,omitempty"`
	Protocols []string `json:"protocols,omitempty"`
}

// IsDecisionModel reports a System One decision model.
func IsDecisionModel(m Model) bool { return m.NeoRouter != nil && m.NeoRouter.Decision }

// PriceCounts count models by price class.
type PriceCounts struct {
	Free int `json:"free"`
	Plan int `json:"plan"`
	Paid int `json:"paid"`
}

// Total is all of them.
func (p PriceCounts) Total() int { return p.Free + p.Plan + p.Paid }

// ModelList is what NeoRouter has of one kind for a key.
type ModelList struct {
	Models []Model
	// NotAllowed counts the models the router has but the key may not use.
	NotAllowed PriceCounts
	// NotAllowedDecisions are the decision models among them.
	NotAllowedDecisions PriceCounts
}

// ModelList lists the models of a kind.
func (c *Client) ModelList(ctx context.Context, conn *Connection, kind string) (ModelList, error) {
	raw, _, err := c.Call(ctx, conn, "/models?type="+url.QueryEscape(kind), CallOptions{})
	if err != nil {
		return ModelList{}, err
	}
	var answer struct {
		Data      []json.RawMessage `json:"data"`
		NeoRouter struct {
			NotAllowed struct {
				PriceCounts
				DecisionModels PriceCounts `json:"decision_models"`
			} `json:"not_allowed_for_key"`
		} `json:"neorouter"`
	}
	if err := decode(raw, &answer); err != nil {
		return ModelList{}, err
	}
	notAllowed := answer.NeoRouter.NotAllowed
	list := ModelList{Models: make([]Model, 0, len(answer.Data)), NotAllowed: notAllowed.PriceCounts, NotAllowedDecisions: notAllowed.DecisionModels}
	for _, item := range answer.Data {
		var m Model
		if json.Unmarshal(item, &m) == nil {
			_ = json.Unmarshal(item, &m.Raw)
			list.Models = append(list.Models, m)
		}
	}
	return list, nil
}

// ListModels is ModelList without the counts.
func (c *Client) ListModels(ctx context.Context, conn *Connection, kind string) ([]Model, error) {
	list, err := c.ModelList(ctx, conn, kind)
	return list.Models, err
}

// Offer is what a connection has for each of the app's roles.
type Offer struct {
	// Roles count the models per role; sandboxes count as one.
	Roles map[string]int `json:"roles"`
	// NotAllowed count the ones the key may not use.
	NotAllowed    map[string]int `json:"notAllowed"`
	LiveProtocols []string       `json:"liveProtocols"`
	// Unavailable says why a role without models cannot be used: one of the
	// Refused reasons.
	Unavailable map[string]string `json:"unavailable"`
}

type cachedOffer struct {
	offer     *Offer
	expiresAt time.Time
}

// DescribeOffer asks NeoRouter what it has for the app's roles. It answers from
// memory for a few minutes unless fresh; a nil conn offers nothing. It fails
// only when NeoRouter answered for no role at all.
func (c *Client) DescribeOffer(ctx context.Context, conn *Connection, fresh bool) (*Offer, error) {
	if conn == nil {
		return nil, nil
	}
	account := conn.Account()
	if !fresh {
		c.mu.Lock()
		cached, ok := c.offers[account]
		c.mu.Unlock()
		if ok && c.o.Now().Before(cached.expiresAt) {
			return cached.offer, nil
		}
	}
	offer, err := c.loadOffer(ctx, conn)
	if err != nil {
		return nil, err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.offers[account] = cachedOffer{offer: offer, expiresAt: c.o.Now().Add(offerTTL)}
	return offer, nil
}

func (c *Client) loadOffer(ctx context.Context, conn *Connection) (*Offer, error) {
	offer := &Offer{Roles: map[string]int{}, NotAllowed: map[string]int{}, LiveProtocols: []string{}, Unavailable: map[string]string{}}
	var (
		mu       sync.Mutex
		asking   sync.WaitGroup
		firstErr error
	)
	for _, role := range c.o.Roles {
		asking.Go(func() {
			if role.Kind == KindSandbox {
				refused, err := c.Sandboxes(conn).probe(ctx)
				mu.Lock()
				defer mu.Unlock()
				if refused != "" {
					offer.Unavailable[role.Name] = refused
				} else if err == nil {
					offer.Roles[role.Name] = 1
				}
				return
			}
			list, err := c.ModelList(ctx, conn, role.Kind)
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				if firstErr == nil {
					firstErr = err
				}
				return
			}
			offer.add(role, list)
		})
	}
	asking.Wait()
	if firstErr != nil && len(offer.Roles) == 0 {
		return nil, firstErr
	}
	return offer, nil
}

func (o *Offer) add(role Role, list ModelList) {
	count, notAllowed := 0, list.NotAllowed
	if role.Kind == KindDecision {
		notAllowed = list.NotAllowedDecisions
	}
	for _, m := range list.Models {
		// The auto entries choose among the models counted here.
		if strings.HasPrefix(m.ID, "auto") || role.Kind == KindDecision && !IsDecisionModel(m) {
			continue
		}
		count++
		if role.Kind != KindLive || m.NeoRouter == nil {
			continue
		}
		for _, protocol := range m.NeoRouter.Protocols {
			if !slices.Contains(o.LiveProtocols, protocol) {
				o.LiveProtocols = append(o.LiveProtocols, protocol)
			}
		}
	}
	o.Roles[role.Name], o.NotAllowed[role.Name] = count, notAllowed.Total()
}
