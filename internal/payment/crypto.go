package payment

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha512"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/htzserv/MBot/internal/netutil"
)

type NOWInvoiceResp struct {
	ID         string `json:"id"`
	InvoiceURL string `json:"invoice_url"`
	OrderID    string `json:"order_id"`
}

// CreateNOWPaymentsInvoice creates a hosted crypto checkout invoice via NOWPayments API v1.
func CreateNOWPaymentsInvoice(apiKey, orderRef, priceUSD, payCurrency, ipnURL, description, socksProxy string) (*NOWInvoiceResp, error) {
	if strings.TrimSpace(apiKey) == "" {
		return nil, errors.New("NOWPayments API key is not configured")
	}
	payload := map[string]any{
		"price_amount":      priceUSD,
		"price_currency":    "usd",
		"order_id":          orderRef,
		"order_description": description,
	}
	if strings.TrimSpace(payCurrency) != "" {
		payload["pay_currency"] = strings.TrimSpace(payCurrency)
	}
	if strings.TrimSpace(ipnURL) != "" {
		payload["ipn_callback_url"] = strings.TrimSpace(ipnURL)
	}
	b, _ := json.Marshal(payload)
	hc := netutil.MakeHTTPClient(15*time.Second, socksProxy, false)
	req, err := http.NewRequest("POST", "https://api.nowpayments.io/v1/invoice", bytes.NewReader(b))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("x-api-key", strings.TrimSpace(apiKey))
	resp, err := hc.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("NOWPayments HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	var out NOWInvoiceResp
	if err := json.Unmarshal(raw, &out); err != nil || out.InvoiceURL == "" {
		return nil, errors.New("invalid NOWPayments invoice response")
	}
	return &out, nil
}

// VerifyNOWPaymentsIPN validates the x-nowpayments-sig HMAC-SHA512 signature over sorted JSON keys.
func VerifyNOWPaymentsIPN(rawBody []byte, sigHeader, ipnSecret string) bool {
	if strings.TrimSpace(ipnSecret) == "" || strings.TrimSpace(sigHeader) == "" {
		return false
	}
	var m map[string]any
	dec := json.NewDecoder(bytes.NewReader(rawBody))
	dec.UseNumber()
	if err := dec.Decode(&m); err != nil {
		return false
	}
	canonical := canonicalSortedJSON(m)
	mac := hmac.New(sha512.New, []byte(strings.TrimSpace(ipnSecret)))
	mac.Write(canonical)
	expected := hex.EncodeToString(mac.Sum(nil))
	return hmac.Equal([]byte(strings.ToLower(expected)), []byte(strings.ToLower(strings.TrimSpace(sigHeader))))
}

func canonicalSortedJSON(v any) []byte {
	switch val := v.(type) {
	case map[string]any:
		keys := make([]string, 0, len(val))
		for k := range val {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		var buf bytes.Buffer
		buf.WriteByte('{')
		for i, k := range keys {
			if i > 0 {
				buf.WriteByte(',')
			}
			kb, _ := json.Marshal(k)
			buf.Write(kb)
			buf.WriteByte(':')
			buf.Write(canonicalSortedJSON(val[k]))
		}
		buf.WriteByte('}')
		return buf.Bytes()
	case []any:
		var buf bytes.Buffer
		buf.WriteByte('[')
		for i, item := range val {
			if i > 0 {
				buf.WriteByte(',')
			}
			buf.Write(canonicalSortedJSON(item))
		}
		buf.WriteByte(']')
		return buf.Bytes()
	default:
		b, _ := json.Marshal(val)
		return b
	}
}
