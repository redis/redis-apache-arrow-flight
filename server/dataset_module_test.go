package server

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"strconv"
	"testing"
	"time"

	"github.com/apache/arrow-go/v18/arrow/flight"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// Run by the benchmark harness against both external Flight endpoints.
func TestExternalFlightDatasets(t *testing.T) {
	addr := os.Getenv("FLIGHT_BENCH_ADDR")
	if addr == "" {
		t.Skip("set FLIGHT_BENCH_ADDR to test an external dataset server")
	}
	admin := adminClient(t, externalDatasetRedisURI(t))
	fc := externalDatasetClient(t, addr)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	var cfg Config
	cfg.setDefaults()
	name := uniqueName("it_flight_external")
	t.Cleanup(func() {
		deleteKeys(admin, keysMatching(t, admin, cfg.KeyPrefix+"ds:{"+name+"}*"))
	})
	rec := int64Record(t, []string{"a", "b"}, []int64{11, 12}, []int64{-11, -12})
	defer rec.Release()

	old := putListGeneration(t, admin, cfg.KeyPrefix, name, rec.Schema(), rec)
	put := putDataset(t, ctx, fc, datasetDesc(name), rec.Schema(), rec, rec)
	if put.Generation <= old.Generation || put.Rows != 4 {
		t.Fatalf("unexpected generation or row count: %+v", put)
	}
	info, err := fc.GetFlightInfo(ctx, datasetDesc(name))
	if err != nil || info.GetTotalRecords() != 4 {
		t.Fatalf("GetFlightInfo: %v, %v", info, err)
	}

	for _, generation := range []int64{old.Generation, put.Generation} {
		ticket, _ := json.Marshal(datasetTicket{Dataset: name, Generation: generation, Columns: []string{"b"}, Batches: []int64{0, 1}})
		schema, rows, batches, err := getDataset(t, ctx, fc, ticket)
		if err != nil || schema.NumFields() != 1 || schema.Field(0).Name != "b" || batches != 1 {
			t.Fatalf("projected read of generation %d: %v, %d batches, %v", generation, schema, batches, err)
		}
		wantRows(t, rows, "-11", "-12")
	}

	list, err := fc.ListFlights(ctx, &flight.Criteria{Expression: []byte(name)})
	if err != nil {
		t.Fatal(err)
	}
	entry, err := list.Recv()
	if path := entry.GetFlightDescriptor().GetPath(); err != nil || len(path) != 1 || path[0] != name {
		t.Fatalf("ListFlights: %v, %v", entry, err)
	}
	if _, err := list.Recv(); !errors.Is(err, io.EOF) {
		t.Fatalf("ListFlights ended with %v", err)
	}

	// A field missing from a live generation is corruption. An absent
	// generation should still produce NotFound.
	key := cfg.KeyPrefix + "ds:{" + name + "}:g" + strconv.FormatInt(put.Generation, 10)
	ticket := info.Endpoint[0].Ticket.Ticket
	if err := admin.HDel(ctx, key, "0:0").Err(); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := getDataset(t, ctx, fc, ticket); status.Code(err) != codes.DataLoss {
		t.Fatalf("missing field: %v", err)
	}
	if err := admin.Del(ctx, key).Err(); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := getDataset(t, ctx, fc, ticket); status.Code(err) != codes.NotFound {
		t.Fatalf("missing generation: %v", err)
	}

	drop, err := fc.DoAction(ctx, &flight.Action{Type: actionDropDataset, Body: []byte(name)})
	if err != nil {
		t.Fatal(err)
	}
	result, err := drop.Recv()
	if err != nil || string(result.Body) != `{"dataset":"`+name+`","dropped":true}` {
		t.Fatalf("drop_dataset: %v, %v", result, err)
	}
	if _, err := drop.Recv(); !errors.Is(err, io.EOF) {
		t.Fatalf("drop_dataset ended with %v", err)
	}
	if _, err := fc.GetFlightInfo(ctx, datasetDesc(name)); status.Code(err) != codes.NotFound {
		t.Fatalf("metadata for dropped dataset: %v", err)
	}

	if os.Getenv("FLIGHT_EXPECT_MODULE") == "module" {
		_, err := fc.GetFlightInfo(ctx, &flight.FlightDescriptor{Type: flight.DescriptorCMD})
		if status.Code(err) != codes.Unimplemented {
			t.Fatalf("module accepted a command descriptor: %v", err)
		}
	}
}
