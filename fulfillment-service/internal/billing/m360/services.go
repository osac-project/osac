/*
Copyright (c) 2026 Red Hat Inc.

Licensed under the Apache License, Version 2.0 (the "License"); you may not use this file except in compliance with the
License. You may obtain a copy of the License at

  http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an
"AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the
specific language governing permissions and limitations under the License.
*/

package m360

import (
	"context"
	"encoding/json"
	"net/url"
	"sort"
	"strconv"
	"strings"

	"github.com/osac-project/osac/fulfillment-service/internal/billing"
)

// M360 wire shapes for services live here so a change in the provider contract touches one place.
type service struct {
	ID   string `json:"Id"`
	Name string `json:"Name"`
}

type priceableAttribute struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// rateCard is one current provider card; its fields sit at the top level in the single-currency response.
type rateCard struct {
	Currency  string        `json:"currency"`
	IsCurrent bool          `json:"isCurrent"`
	Rows      []rateCardRow `json:"rows"`
}

type rateCardRow struct {
	PriceDimID      string      `json:"priceDimId"`
	PriceMethod     string      `json:"priceMethod"`
	UnitRate        json.Number `json:"unitRate"` // keeps the provider's text, including exponent form
	AttributeValues []struct {
		Name  string `json:"attributeName"`
		Value string `json:"attributeValue"`
	} `json:"attributeValues"`
}

// ListServices implements billing.Adapter.
func (a *adapter) ListServices(ctx context.Context) ([]billing.Service, error) {
	const op = "ListServices"
	items, err := getAllPages[service](ctx, a.client, op, "/services", nil)
	if err != nil {
		return nil, err
	}
	services := make([]billing.Service, 0, len(items))
	for _, item := range items {
		if item.ID == "" || item.Name == "" {
			return nil, &billing.Error{Reason: billing.ReasonMalformed, Op: op}
		}
		services = append(services, billing.Service{Ref: billing.NewServiceRef(item.ID), Name: item.Name})
	}
	return services, nil
}

type rateCardSummary struct {
	Currency  string `json:"currency"`
	IsCurrent bool   `json:"isCurrent"`
}

type rateCardPage[T any] struct {
	Content       []T  `json:"content"`
	Page          *int `json:"page"`
	Size          *int `json:"size"`
	TotalElements *int `json:"totalElements"`
	TotalPages    *int `json:"totalPages"`
}

// FindServiceByName implements billing.Adapter.
func (a *adapter) FindServiceByName(ctx context.Context, name string) (billing.ServiceRef, error) {
	const op = "FindServiceByName"
	services, err := getAllPages[service](ctx, a.client, op, "/services", url.Values{"q": {name}})
	if err != nil {
		return billing.ServiceRef{}, err
	}
	var matches []service
	for _, item := range services {
		if item.Name == name {
			matches = append(matches, item)
		}
	}
	switch len(matches) {
	case 0:
		return billing.ServiceRef{}, billing.ErrServiceNotFound
	case 1:
		if matches[0].ID == "" {
			return billing.ServiceRef{}, &billing.Error{Reason: billing.ReasonMalformed, Op: op}
		}
		return billing.NewServiceRef(matches[0].ID), nil
	default:
		return billing.ServiceRef{}, &billing.Error{Reason: billing.ReasonAmbiguous, Op: op}
	}
}

// ListPriceableAttributes implements billing.Adapter.
func (a *adapter) ListPriceableAttributes(ctx context.Context, svc billing.ServiceRef) ([]billing.PriceableAttribute, error) {
	const op = "ListPriceableAttributes"
	items, err := getAllPages[priceableAttribute](ctx, a.client, op, "/services/"+url.PathEscape(svc.ID())+"/priceable-attributes", nil)
	if err != nil {
		return nil, notFoundOn404(op, err)
	}
	attrs := make([]billing.PriceableAttribute, 0, len(items))
	for _, item := range items {
		if item.ID == "" {
			return nil, &billing.Error{Reason: billing.ReasonMalformed, Op: op}
		}
		attrs = append(attrs, billing.PriceableAttribute{ID: item.ID, Name: item.Name})
	}
	return attrs, nil
}

func getRateCardPages[T any](ctx context.Context, c *client, op, path string, missing error) ([]T, error) {
	var items []T
	var totalPages, totalElements int
	for page := 0; page < maxPages; page++ {
		query := url.Values{"page": {strconv.Itoa(page)}, "size": {strconv.Itoa(maxPageSize)}}
		var raw rateCardPage[T]
		if err := c.get(ctx, op, path, query, &raw); err != nil {
			if page == 0 && missing != nil && isNotFound(err) {
				return nil, missing
			}
			return nil, err
		}
		if raw.Content == nil || raw.Page == nil || *raw.Page != page || raw.Size == nil || *raw.Size < 0 ||
			*raw.Size > maxPageSize || len(raw.Content) > maxPageSize || raw.TotalElements == nil ||
			raw.TotalPages == nil || *raw.TotalPages < 0 || *raw.TotalPages > maxPages {
			return nil, &billing.Error{Reason: billing.ReasonMalformed, Op: op}
		}
		if page == 0 {
			totalPages, totalElements = *raw.TotalPages, *raw.TotalElements
		} else if *raw.TotalPages != totalPages || *raw.TotalElements != totalElements {
			return nil, &billing.Error{Reason: billing.ReasonMalformed, Op: op}
		}
		if totalPages == 0 && (totalElements != 0 || len(raw.Content) != 0) {
			return nil, &billing.Error{Reason: billing.ReasonMalformed, Op: op}
		}
		items = append(items, raw.Content...)
		if page+1 >= totalPages {
			if len(items) != totalElements {
				return nil, &billing.Error{Reason: billing.ReasonMalformed, Op: op}
			}
			return items, nil
		}
	}
	return nil, &billing.Error{Reason: billing.ReasonMalformed, Op: op}
}

// ListServiceRateCardCurrencies implements billing.Adapter.
func (a *adapter) ListServiceRateCardCurrencies(ctx context.Context, svc billing.ServiceRef) ([]string, error) {
	const op = "ListServiceRateCardCurrencies"
	path := "/services/" + url.PathEscape(svc.ID()) + "/rate-cards"
	cards, err := getRateCardPages[rateCardSummary](ctx, a.client, op, path, nil)
	if err != nil {
		return nil, err
	}
	currencies := make([]string, 0)
	seen := make(map[string]struct{})
	for _, card := range cards {
		if !card.IsCurrent {
			continue
		}
		currency := strings.ToUpper(card.Currency)
		if !validCurrencyCode(currency) {
			return nil, &billing.Error{Reason: billing.ReasonMalformed, Op: op}
		}
		if _, ok := seen[currency]; !ok {
			seen[currency] = struct{}{}
			currencies = append(currencies, currency)
		}
	}
	sort.Strings(currencies)
	return currencies, nil
}

// GetServiceRateCard implements billing.Adapter.
func (a *adapter) GetServiceRateCard(ctx context.Context, svc billing.ServiceRef, currency string) (billing.RateCard, error) {
	const op = "GetServiceRateCard"
	if currency == "" {
		return billing.RateCard{}, &billing.Error{Reason: billing.ReasonMalformed, Op: op}
	}
	var raw rateCard
	path := "/services/" + url.PathEscape(svc.ID()) + "/rate-cards/" + url.PathEscape(currency)
	if err := a.client.get(ctx, op, path, nil, &raw); err != nil {
		if isNotFound(err) {
			return billing.RateCard{}, billing.ErrRateCardNotFound
		}
		return billing.RateCard{}, err
	}
	if raw.Currency == "" {
		return billing.RateCard{}, &billing.Error{Reason: billing.ReasonMalformed, Op: op}
	}
	if !strings.EqualFold(raw.Currency, currency) {
		return billing.RateCard{}, &billing.Error{Reason: billing.ReasonCurrencyMismatch, Op: op}
	}
	if len(raw.Rows) == 0 {
		return billing.RateCard{}, billing.ErrRateCardNotFound
	}
	return toBillingRateCard(raw, currency), nil
}

// ListServiceRateCards implements billing.Adapter using M360's all-currency route.
func (a *adapter) ListServiceRateCards(ctx context.Context, svc billing.ServiceRef) ([]billing.RateCard, error) {
	const op = "ListServiceRateCards"
	path := "/services/" + url.PathEscape(svc.ID()) + "/rate-cards"
	items, err := getRateCardPages[rateCard](ctx, a.client, op, path, billing.ErrRateCardNotFound)
	if err != nil {
		return nil, err
	}
	cards := make([]billing.RateCard, 0, len(items))
	for _, item := range items {
		if !item.IsCurrent {
			continue
		}
		if item.Currency == "" {
			return nil, &billing.Error{Reason: billing.ReasonMalformed, Op: op}
		}
		cards = append(cards, toBillingRateCard(item, item.Currency))
	}
	return cards, nil
}

func toBillingRateCard(raw rateCard, currency string) billing.RateCard {
	card := billing.RateCard{Currency: currency, Rows: make([]billing.RateRow, 0, len(raw.Rows))}
	// Rows are mapped faithfully as the provider sent them, including empties and unparsed numeric text;
	// downstream owns deciding which row shapes it can price.
	for _, row := range raw.Rows {
		out := billing.RateRow{DimensionID: row.PriceDimID, PriceMethod: row.PriceMethod, UnitRate: row.UnitRate.String()}
		for _, v := range row.AttributeValues {
			out.AttributeValues = append(out.AttributeValues, billing.AttributeValue{Name: v.Name, Value: v.Value})
		}
		card.Rows = append(card.Rows, out)
	}
	return card
}

func validCurrencyCode(value string) bool {
	if len(value) != 3 {
		return false
	}
	for _, r := range value {
		if r < 'A' || r > 'Z' {
			return false
		}
	}
	return true
}
