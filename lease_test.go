package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"rangerradio/radio"
)

func TestRenewLease(t *testing.T) {
	live := map[string]bool{"abc": true}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req radio.LeaseRequest
		json.NewDecoder(r.Body).Decode(&req)
		if r.URL.Path != radio.PathLease || !live[req.ID] {
			w.WriteHeader(http.StatusGone)
			return
		}
		json.NewEncoder(w).Encode(radio.Lease{ID: req.ID})
	}))
	defer srv.Close()
	a := NewApp()
	if gone, err := a.renewLease(context.Background(), srv.URL, "abc"); gone || err != nil {
		t.Fatalf("live lease: gone %v err %v", gone, err)
	}
	if gone, err := a.renewLease(context.Background(), srv.URL, "old"); !gone || err != nil {
		t.Fatalf("ended lease: gone %v err %v", gone, err)
	}
}

func TestHoldLeaseReplaces(t *testing.T) {
	a := NewApp()
	p := &provider{key: "vega", base: "http://vega.local:8765"}
	a.holdLease(p, &radio.Lease{ID: "one"})
	a.holdLease(p, &radio.Lease{ID: "two"})
	if a.lease == nil || a.lease.ID != "two" {
		t.Fatalf("held %+v, want the latest", a.lease)
	}
	a.holdLease(p, nil) // a provider that grants none
	if a.lease != nil {
		t.Fatal("a play without a lease should let the old one go")
	}
}
