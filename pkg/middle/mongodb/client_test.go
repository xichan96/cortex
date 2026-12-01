package mongodb

import (
	"context"
	"errors"
	"testing"
	"time"

	"go.mongodb.org/mongo-driver/bson"

	cerrors "github.com/xichan96/cortex/pkg/errors"
)

// defaultTestConfig mirrors the defaults installed by NewClient. NewClient
// cannot be exercised without a live MongoDB, so option behaviour is tested by
// applying the same ClientOptionFuncs to this config directly.
func defaultTestConfig() *Config {
	return &Config{
		MaxPoolSize:       defaultMaxPoolSize,
		MinPoolSize:       defaultMinPoolSize,
		Direct:            defaultDirect,
		SocketTimeout:     defaultSocketTimeout,
		ConnTimeout:       defaultConnTimeout,
		MaxConnIdleTime:   defaultMaxConnIdleTime,
		HeartbeatInterval: defaultHeartbeatInterval,
		LocalThreshold:    defaultLocalThreshold,
		RetryRead:         defaultRetryRead,
		RetryWrite:        defaultRetryWrite,
	}
}

func applyOptions(opts ...ClientOptionFunc) *Config {
	c := &Client{Config: defaultTestConfig()}
	for _, opt := range opts {
		opt(c)
	}
	return c.Config
}

func TestConnectionOptions(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		opts []ClientOptionFunc
		want func(t *testing.T, c *Config)
	}{
		{
			name: "set uri",
			opts: []ClientOptionFunc{SetURI("mongodb://example:27017")},
			want: func(t *testing.T, c *Config) {
				t.Helper()
				if c.URI != "mongodb://example:27017" {
					t.Fatalf("URI = %q", c.URI)
				}
			},
		},
		{
			name: "empty uri is ignored",
			opts: []ClientOptionFunc{SetURI("")},
			want: func(t *testing.T, c *Config) {
				t.Helper()
				if c.URI != "" {
					t.Fatalf("URI = %q, want unchanged", c.URI)
				}
			},
		},
		{
			name: "basic auth",
			opts: []ClientOptionFunc{SetBasicAuth("user", "pass")},
			want: func(t *testing.T, c *Config) {
				t.Helper()
				if c.Username != "user" || c.Password != "pass" {
					t.Fatalf("auth = %q/%q", c.Username, c.Password)
				}
			},
		},
		{
			name: "database and collection",
			opts: []ClientOptionFunc{SetDatabase("db"), SetCollection("coll")},
			want: func(t *testing.T, c *Config) {
				t.Helper()
				if c.Database != "db" || c.Collection != "coll" {
					t.Fatalf("db/coll = %q/%q", c.Database, c.Collection)
				}
			},
		},
		{
			name: "pool sizes",
			opts: []ClientOptionFunc{SetMaxPoolSize(50), SetMinPoolSize(5)},
			want: func(t *testing.T, c *Config) {
				t.Helper()
				if c.MaxPoolSize != 50 || c.MinPoolSize != 5 {
					t.Fatalf("pool = %d/%d", c.MaxPoolSize, c.MinPoolSize)
				}
			},
		},
		{
			name: "negative pool sizes are ignored",
			opts: []ClientOptionFunc{SetMaxPoolSize(-1), SetMinPoolSize(-1)},
			want: func(t *testing.T, c *Config) {
				t.Helper()
				if c.MaxPoolSize != defaultMaxPoolSize || c.MinPoolSize != defaultMinPoolSize {
					t.Fatalf("pool = %d/%d, want defaults", c.MaxPoolSize, c.MinPoolSize)
				}
			},
		},
		{
			name: "zero pool sizes are accepted",
			opts: []ClientOptionFunc{SetMaxPoolSize(0), SetMinPoolSize(0)},
			want: func(t *testing.T, c *Config) {
				t.Helper()
				if c.MaxPoolSize != 0 || c.MinPoolSize != 0 {
					t.Fatalf("pool = %d/%d, want 0/0", c.MaxPoolSize, c.MinPoolSize)
				}
			},
		},
		{
			name: "direct",
			opts: []ClientOptionFunc{SetDirect(true)},
			want: func(t *testing.T, c *Config) {
				t.Helper()
				if !c.Direct {
					t.Fatal("Direct = false, want true")
				}
			},
		},
		{
			name: "timeouts",
			opts: []ClientOptionFunc{SetSocketTimeout(5), SetConnectTimeout(7), SetMaxConnIdleTime(9), SetHeartbeatInterval(11)},
			want: func(t *testing.T, c *Config) {
				t.Helper()
				if c.SocketTimeout != 5*time.Second || c.ConnTimeout != 7*time.Second ||
					c.MaxConnIdleTime != 9*time.Second || c.HeartbeatInterval != 11*time.Second {
					t.Fatalf("timeouts = %v/%v/%v/%v", c.SocketTimeout, c.ConnTimeout, c.MaxConnIdleTime, c.HeartbeatInterval)
				}
			},
		},
		{
			name: "negative timeouts are ignored",
			opts: []ClientOptionFunc{SetSocketTimeout(-1), SetConnectTimeout(-1), SetMaxConnIdleTime(-1), SetHeartbeatInterval(-1)},
			want: func(t *testing.T, c *Config) {
				t.Helper()
				if c.SocketTimeout != defaultSocketTimeout || c.ConnTimeout != defaultConnTimeout ||
					c.MaxConnIdleTime != defaultMaxConnIdleTime || c.HeartbeatInterval != defaultHeartbeatInterval {
					t.Fatalf("timeouts = %v/%v/%v/%v, want defaults", c.SocketTimeout, c.ConnTimeout, c.MaxConnIdleTime, c.HeartbeatInterval)
				}
			},
		},
		{
			name: "local threshold uses milliseconds",
			opts: []ClientOptionFunc{SetLocalThreshold(25)},
			want: func(t *testing.T, c *Config) {
				t.Helper()
				if c.LocalThreshold != 25*time.Millisecond {
					t.Fatalf("LocalThreshold = %v", c.LocalThreshold)
				}
			},
		},
		{
			name: "negative local threshold is ignored",
			opts: []ClientOptionFunc{SetLocalThreshold(-1)},
			want: func(t *testing.T, c *Config) {
				t.Helper()
				if c.LocalThreshold != defaultLocalThreshold {
					t.Fatalf("LocalThreshold = %v, want default %v", c.LocalThreshold, defaultLocalThreshold)
				}
			},
		},
		{
			name: "retry flags",
			opts: []ClientOptionFunc{SetRetryRead(false), SetRetryWrite(false)},
			want: func(t *testing.T, c *Config) {
				t.Helper()
				if c.RetryRead || c.RetryWrite {
					t.Fatalf("retry = %v/%v, want false/false", c.RetryRead, c.RetryWrite)
				}
			},
		},
	}

	for _, tt := range tests {
		tt := tt
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			tt.want(t, applyOptions(tt.opts...))
		})
	}
}

func TestReadConcernOption(t *testing.T) {
	t.Parallel()

	cfg := applyOptions(SetReadConcern("majority"))
	if cfg.readConcern == nil {
		t.Fatal("readConcern is nil after SetReadConcern")
	}
	if level := cfg.readConcern.GetLevel(); level != "majority" {
		t.Fatalf("level = %q, want majority", level)
	}

	empty := applyOptions(SetReadConcern(""))
	if empty.readConcern != nil {
		t.Fatal("empty level should not install a read concern")
	}
}

func TestWriteConcernOption(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		in   interface{}
		want interface{} // nil means no write concern installed
	}{
		{name: "zero", in: 0, want: 0},
		{name: "one", in: 1, want: 1},
		{name: "two is ignored", in: 2, want: nil},
		{name: "negative is ignored", in: -1, want: nil},
		// writeconcern.New(WMajority()) normalises the option to the "majority" string.
		{name: "majority", in: "majority", want: "majority"},
		{name: "other string is ignored", in: "all", want: nil},
		{name: "unsupported type is ignored", in: true, want: nil},
	}

	for _, tt := range tests {
		tt := tt
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			cfg := applyOptions(SetWriteConcern(tt.in))
			if tt.want == nil {
				if cfg.writeConcern != nil {
					t.Fatalf("writeConcern = %+v, want nil", cfg.writeConcern)
				}
				return
			}
			if cfg.writeConcern == nil {
				t.Fatalf("writeConcern is nil, want W=%v", tt.want)
			}
			if cfg.writeConcern.W != tt.want {
				t.Fatalf("W = %v (%T), want %v (%T)", cfg.writeConcern.W, cfg.writeConcern.W, tt.want, tt.want)
			}
		})
	}
}

func TestNewClientAgainstFakeServer(t *testing.T) {
	fake := &fakeMongo{updateMatched: 1, updateModified: 1, deleteCount: 1}
	addr := listenFakeMongo(t, fake)

	client, err := NewClient(
		SetURI("mongodb://"+addr+"/?directConnection=true"),
		SetDatabase("testdb"),
		SetCollection("testcoll"),
		SetReadConcern("local"),
		SetWriteConcern(1),
	)
	if err != nil {
		t.Fatalf("NewClient against fake server: %v", err)
	}
	t.Cleanup(func() { _ = client.Close(context.Background()) })

	if client.Coll == nil || client.DB == nil || client.Client == nil {
		t.Fatal("NewClient returned a client with nil handles")
	}
	if got := client.Coll.GetCollectionName(); got != "testcoll" {
		t.Fatalf("collection = %q, want testcoll", got)
	}
	if client.Config.readConcern == nil || client.Config.writeConcern == nil {
		t.Fatal("read/write concern options were not applied")
	}

	var docs []bson.M
	if err := client.FindAll(context.Background(), bson.M{}, &docs); err != nil {
		t.Fatalf("FindAll through NewClient: %v", err)
	}
}

// TestNewClientRejectsInvalidURI covers the synchronous failure path of
// NewClient. Successful connections (qmgo.Open/Ping against a live server) and
// the Collection/clone helpers, which require a real *qmgo.Database, are not
// covered here by design: they cannot run without a MongoDB deployment.
func TestNewClientRejectsInvalidURI(t *testing.T) {
	t.Parallel()

	c, err := NewClient(SetURI("http://127.0.0.1:27017"))
	if err == nil {
		if c != nil {
			c.Close(context.Background())
		}
		t.Fatal("NewClient with an unsupported URI scheme returned nil error")
	}
	if c != nil {
		t.Fatalf("NewClient returned a client alongside error %v", err)
	}
	if !errors.Is(err, cerrors.EC_CONNECTION_FAILED) {
		t.Fatalf("error = %v, want EC_CONNECTION_FAILED", err)
	}
}
