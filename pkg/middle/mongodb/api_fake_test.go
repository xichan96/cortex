package mongodb

import (
	"context"
	"errors"
	"testing"

	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"

	cerrors "github.com/xichan96/cortex/pkg/errors"
)

func TestFindAllAndFindOne(t *testing.T) {
	c, fake := newFakeClient(t)
	ctx := context.Background()

	fake.mu.Lock()
	fake.findDocs = []bson.M{{
		"_id":  primitive.NewObjectID(),
		"name": "alpha",
	}}
	fake.mu.Unlock()

	var all []bson.M
	if err := c.FindAll(ctx, bson.M{"name": "alpha"}, &all); err != nil {
		t.Fatalf("FindAll: %v", err)
	}
	if len(all) != 1 || all[0]["name"] != "alpha" {
		t.Fatalf("FindAll result = %+v", all)
	}

	var one bson.M
	if err := c.FindOne(ctx, bson.M{"name": "alpha"}, &one); err != nil {
		t.Fatalf("FindOne: %v", err)
	}
	if one["name"] != "alpha" {
		t.Fatalf("FindOne result = %+v", one)
	}

	fake.mu.Lock()
	fake.findDocs = nil
	fake.mu.Unlock()

	var none bson.M
	if err := c.FindOne(ctx, bson.M{"name": "missing"}, &none); !errors.Is(err, cerrors.EC_DATA_NOT_FOUND) {
		t.Fatalf("FindOne empty = %v, want EC_DATA_NOT_FOUND", err)
	}
}

func TestInsertOneInsertAndBulk(t *testing.T) {
	c, _ := newFakeClient(t)
	ctx := context.Background()

	id, err := c.InsertOne(ctx, bson.M{"name": "gamma"})
	if err != nil {
		t.Fatalf("InsertOne: %v", err)
	}
	if id == "" {
		t.Fatal("InsertOne returned an empty id")
	}

	if err := c.Insert(ctx, []interface{}{bson.M{"n": 1}, bson.M{"n": 2}}); err != nil {
		t.Fatalf("Insert: %v", err)
	}

	// qmgo rejects an empty slice before reaching the server.
	if err := c.Insert(ctx, []interface{}{}); !errors.Is(err, cerrors.EC_INTERNAL_ERROR) {
		t.Fatalf("Insert(empty) = %v, want EC_INTERNAL_ERROR", err)
	}

	bulk := c.GetBulkContainer("testcoll")
	bulk.InsertOne(bson.M{"bulk": 1}).Remove(bson.M{"bulk": 1})
	if err := c.BulkExecute(ctx, bulk); err != nil {
		t.Fatalf("BulkExecute: %v", err)
	}
}

func TestQueryByPaging(t *testing.T) {
	c, fake := newFakeClient(t)
	ctx := context.Background()

	fake.mu.Lock()
	fake.count = 7
	fake.findDocs = []bson.M{{"name": "beta"}}
	fake.mu.Unlock()

	var docs []bson.M
	total, err := c.QueryByPaging(ctx, bson.M{}, []string{"+name"}, 2, 3, &docs)
	if err != nil {
		t.Fatalf("QueryByPaging: %v", err)
	}
	if total != 7 {
		t.Fatalf("total = %d, want 7", total)
	}
	if len(docs) != 1 || docs[0]["name"] != "beta" {
		t.Fatalf("docs = %+v", docs)
	}

	// A nil sort slice skips the Sort call but still counts and pages.
	total, err = c.QueryByPaging(ctx, bson.M{}, nil, 1, 10, &docs)
	if err != nil || total != 7 {
		t.Fatalf("QueryByPaging(nil sort) = (%d, %v)", total, err)
	}
}

func TestUpdateDeleteAndConcernPaths(t *testing.T) {
	c, fake := newFakeClient(t)
	ctx := context.Background()

	if err := c.Update(ctx, bson.M{"name": "alpha"}, bson.M{"name": "beta"}); err != nil {
		t.Fatalf("Update: %v", err)
	}

	fake.mu.Lock()
	fake.updateMatched = 0
	fake.updateModified = 0
	fake.mu.Unlock()

	// qmgo maps a zero match count to ErrNoSuchDocuments.
	if err := c.Update(ctx, bson.M{"name": "missing"}, bson.M{"name": "x"}); !errors.Is(err, cerrors.EC_DATA_NOT_FOUND) {
		t.Fatalf("Update(miss) = %v, want EC_DATA_NOT_FOUND", err)
	}

	fake.mu.Lock()
	fake.updateMatched = 5
	fake.updateModified = 4
	fake.deleteCount = 3
	fake.mu.Unlock()

	if err := c.UpdateMany(ctx, bson.M{}, bson.M{"seen": true}); err != nil {
		t.Fatalf("UpdateMany: %v", err)
	}
	if err := c.DeleteAll(ctx, bson.M{"seen": true}); err != nil {
		t.Fatalf("DeleteAll: %v", err)
	}
}

func TestCollectionClonesClient(t *testing.T) {
	c, _ := newFakeClient(t)

	clone := c.Collection("other")
	if clone == c {
		t.Fatal("Collection returned the original client")
	}
	if clone.Coll == c.Coll {
		t.Fatal("Collection did not rebind the collection")
	}
	if got := clone.Coll.GetCollectionName(); got != "other" {
		t.Fatalf("clone collection = %q, want other", got)
	}
	if got := c.Coll.GetCollectionName(); got != "testcoll" {
		t.Fatalf("original collection mutated to %q", got)
	}
	if clone.Config != c.Config || clone.DB != c.DB {
		t.Fatal("clone did not preserve the shared client state")
	}
}

func TestCommandErrorsMapToInternalError(t *testing.T) {
	c, fake := newFakeClient(t)
	ctx := context.Background()

	fake.mu.Lock()
	fake.errors = map[string]bson.M{
		"find": {
			"ok":     int32(0),
			"errmsg": "boom",
			"code":   int32(2),
		},
	}
	fake.mu.Unlock()

	var docs []bson.M
	err := c.FindAll(ctx, bson.M{}, &docs)
	if !errors.Is(err, cerrors.EC_INTERNAL_ERROR) {
		t.Fatalf("FindAll command error = %v, want EC_INTERNAL_ERROR", err)
	}
	if err == nil || err.Error() == "" {
		t.Fatal("command error should keep a message")
	}
}
