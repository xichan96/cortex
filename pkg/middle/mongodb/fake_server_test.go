package mongodb

import (
	"bytes"
	"context"
	"encoding/binary"
	"fmt"
	"io"
	"net"
	"sync"
	"testing"
	"time"

	"github.com/qiniu/qmgo"
	qopts "github.com/qiniu/qmgo/options"
	"go.mongodb.org/mongo-driver/bson"
	officialOpts "go.mongodb.org/mongo-driver/mongo/options"
	"go.mongodb.org/mongo-driver/x/mongo/driver/wiremessage"
)

// fakeMongo is an in-memory stand-in for a mongod. It is wired into the driver
// through ClientOptions.SetDialer: each dial returns one end of a net.Pipe and
// runs the wire-protocol loop on the other, so no socket or MongoDB process is
// involved.
type fakeMongo struct {
	mu sync.Mutex

	count          int64
	updateMatched  int64
	updateModified int64
	deleteCount    int64
	findDocs       []bson.M
	errors         map[string]bson.M
	commands       []string
}

func (f *fakeMongo) DialContext(ctx context.Context, _, _ string) (net.Conn, error) {
	client, server := net.Pipe()
	go f.serve(server)
	return client, nil
}

func (f *fakeMongo) serve(conn net.Conn) {
	defer func() { _ = conn.Close() }()

	for {
		reqID, opCode, payload, err := readWireMessage(conn)
		if err != nil {
			return
		}

		var doc []byte
		switch opCode {
		case wiremessage.OpQuery:
			doc, err = opQueryDocument(payload)
		case wiremessage.OpMsg:
			doc, err = opMsgDocument(payload)
		default:
			err = fmt.Errorf("unsupported opcode %d", opCode)
		}
		if err != nil {
			return
		}

		reply, err := bson.Marshal(f.handle(commandName(doc)))
		if err != nil {
			return
		}

		if opCode == wiremessage.OpQuery {
			err = writeOpReply(conn, reqID, reply)
		} else {
			err = writeOpMsg(conn, reqID, reply)
		}
		if err != nil {
			return
		}
	}
}

func (f *fakeMongo) handle(command string) bson.M {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.commands = append(f.commands, command)

	if doc, ok := f.errors[command]; ok {
		return doc
	}

	switch command {
	case "hello", "isMaster", "ismaster":
		return helloReply()
	case "find":
		return cursorReply(f.findDocs)
	case "aggregate": // mongo.Collection.CountDocuments uses an aggregate pipeline.
		if f.count > 0 {
			return cursorReply([]bson.M{{"n": f.count}})
		}
		return cursorReply(nil)
	case "insert":
		return writeReply(1)
	case "update":
		return bson.M{
			"ok":        int32(1),
			"n":         f.updateMatched,
			"nModified": f.updateModified,
		}
	case "delete":
		return bson.M{"ok": int32(1), "n": f.deleteCount}
	case "getMore":
		return cursorReply(nil)
	case "killCursors":
		return bson.M{"ok": int32(1), "cursorsKilled": bson.A{}, "cursorsNotFound": bson.A{}, "cursorsAlive": bson.A{}}
	default: // ping, endSessions, ...
		return bson.M{"ok": int32(1)}
	}
}

func helloReply() bson.M {
	return bson.M{
		"ok":                           int32(1),
		"helloOk":                      true,
		"ismaster":                     true,
		"isWritablePrimary":            true,
		"maxBsonObjectSize":            int32(16 * 1024 * 1024),
		"maxMessageSizeBytes":          int32(48 * 1000 * 1000),
		"maxWriteBatchSize":            int32(100000),
		"localTime":                    time.Now(),
		"logicalSessionTimeoutMinutes": int32(30),
		"minWireVersion":               int32(0),
		"maxWireVersion":               int32(17),
		"readOnly":                     false,
	}
}

func cursorReply(batch []bson.M) bson.M {
	docs := make(bson.A, 0, len(batch))
	for _, d := range batch {
		docs = append(docs, d)
	}
	return bson.M{
		"ok": int32(1),
		"cursor": bson.M{
			"id":         int64(0),
			"ns":         "testdb.testcoll",
			"firstBatch": docs,
		},
	}
}

func writeReply(n int32) bson.M {
	return bson.M{"ok": int32(1), "n": n}
}

func readWireMessage(r io.Reader) (reqID int32, opCode wiremessage.OpCode, payload []byte, err error) {
	var header [16]byte
	if _, err = io.ReadFull(r, header[:]); err != nil {
		return 0, 0, nil, err
	}
	length := int(int32(binary.LittleEndian.Uint32(header[0:4]))) //nolint:gosec // wire length is a signed int32 by protocol.
	if length < 16 {
		return 0, 0, nil, fmt.Errorf("invalid message length %d", length)
	}
	reqID = int32(binary.LittleEndian.Uint32(header[4:8]))                        //nolint:gosec // protocol field.
	opCode = wiremessage.OpCode(int32(binary.LittleEndian.Uint32(header[12:16]))) //nolint:gosec // protocol field.
	payload = make([]byte, length-16)
	if _, err = io.ReadFull(r, payload); err != nil {
		return 0, 0, nil, err
	}
	return reqID, opCode, payload, nil
}

// opQueryDocument extracts the query document from an OP_QUERY payload:
// flags (4), full-collection-name cstring, numberToSkip (4), numberToReturn (4),
// then the document.
func opQueryDocument(payload []byte) ([]byte, error) {
	if len(payload) < 4 {
		return nil, io.ErrUnexpectedEOF
	}
	rest := payload[4:]
	end := bytes.IndexByte(rest, 0)
	if end < 0 {
		return nil, io.ErrUnexpectedEOF
	}
	rest = rest[end+1:]
	if len(rest) < 8 {
		return nil, io.ErrUnexpectedEOF
	}
	return rest[8:], nil
}

// opMsgDocument returns the kind-0 body of an OP_MSG payload: flagBits (4),
// then sections. Kind-1 document sequences are skipped.
func opMsgDocument(payload []byte) ([]byte, error) {
	if len(payload) < 5 {
		return nil, io.ErrUnexpectedEOF
	}
	rest := payload[4:]
	for len(rest) > 0 {
		kind := rest[0]
		rest = rest[1:]
		if len(rest) < 4 {
			return nil, io.ErrUnexpectedEOF
		}
		size := int(int32(binary.LittleEndian.Uint32(rest[0:4]))) //nolint:gosec // protocol field.
		if size < 5 || size > len(rest) {
			return nil, fmt.Errorf("invalid section size %d", size)
		}
		if kind == 0 {
			return rest[:size], nil
		}
		rest = rest[size:]
	}
	return nil, io.ErrUnexpectedEOF
}

func commandName(doc []byte) string {
	elements, err := bson.Raw(doc).Elements()
	if err != nil || len(elements) == 0 {
		return ""
	}
	return elements[0].Key()
}

func writeOpReply(w io.Writer, responseTo int32, doc []byte) error {
	payload := make([]byte, 0, 20+len(doc))
	payload = append(payload, make([]byte, 4)...)          // responseFlags
	payload = append(payload, make([]byte, 8)...)          // cursorID
	payload = append(payload, make([]byte, 4)...)          // startingFrom
	payload = binary.LittleEndian.AppendUint32(payload, 1) // numberReturned
	payload = append(payload, doc...)
	return writeMessage(w, responseTo, int32(wiremessage.OpReply), payload)
}

func writeOpMsg(w io.Writer, responseTo int32, doc []byte) error {
	payload := make([]byte, 0, 5+len(doc))
	payload = append(payload, make([]byte, 4)...) // flagBits
	payload = append(payload, 0)                  // section kind 0
	payload = append(payload, doc...)
	return writeMessage(w, responseTo, int32(wiremessage.OpMsg), payload)
}

func writeMessage(w io.Writer, responseTo int32, opCode int32, payload []byte) error {
	msg := make([]byte, 16, 16+len(payload))
	binary.LittleEndian.PutUint32(msg[0:4], uint32(16+len(payload))) //nolint:gosec // protocol field.
	binary.LittleEndian.PutUint32(msg[4:8], 1)                       // requestID
	binary.LittleEndian.PutUint32(msg[8:12], uint32(responseTo))     //nolint:gosec // protocol field.
	binary.LittleEndian.PutUint32(msg[12:16], uint32(opCode))        //nolint:gosec // protocol field.
	msg = append(msg, payload...)
	_, err := w.Write(msg)
	return err
}

// listenFakeMongo exposes fakeMongo on a loopback listener. NewClient has no
// dialer hook, so the only way to exercise its qmgo.Open wiring is a real
// socket; the listener is local and served by the in-process fake, so no
// external MongoDB is involved.
func listenFakeMongo(t *testing.T, fake *fakeMongo) string {
	t.Helper()

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Skipf("loopback listener unavailable: %v", err)
	}
	t.Cleanup(func() { _ = ln.Close() })

	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go fake.serve(conn)
		}
	}()
	return ln.Addr().String()
}

// newFakeClient starts a fakeMongo and returns an API Client bound to it.
func newFakeClient(t *testing.T) (*Client, *fakeMongo) {
	t.Helper()

	fake := &fakeMongo{updateMatched: 1, updateModified: 1, deleteCount: 1}
	opts := qopts.ClientOptions{ClientOptions: officialOpts.Client().
		ApplyURI("mongodb://fake:27017/?directConnection=true").
		SetDialer(fake).
		SetServerSelectionTimeout(5 * time.Second).
		SetConnectTimeout(5 * time.Second)}

	qc, err := qmgo.Open(context.Background(), &qmgo.Config{
		Uri:      "mongodb://fake:27017/?directConnection=true",
		Database: "testdb",
		Coll:     "testcoll",
	}, opts)
	if err != nil {
		t.Fatalf("qmgo.Open against fake server: %v", err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = qc.Client.Close(ctx)
	})

	return &Client{
		Client: qc.Client,
		Config: defaultTestConfig(),
		DB:     qc.Database,
		Coll:   qc.Collection,
	}, fake
}
