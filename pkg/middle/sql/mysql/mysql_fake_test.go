package mysql

import (
	"bytes"
	"context"
	"encoding/binary"
	"io"
	"net"
	"strings"
	"sync"
	"testing"

	drivermysql "github.com/go-sql-driver/mysql"
)

// fakeMySQLAddr and fakeMySQLReplicaAddr are DSN addresses intercepted by the
// fake dialer below. They never resolve: the driver is handed one end of an
// in-memory pipe instead of a real socket.
const (
	fakeMySQLAddr        = "fake-mysql:3306"
	fakeMySQLReplicaAddr = "fake-mysql-replica:3306"
)

var installFakeMySQLDialOnce sync.Once

// installFakeMySQLDialer teaches go-sql-driver to dial our in-memory server for
// the two fake addresses. Every other address (notably the closed 127.0.0.1:1
// used by the connection-error test) falls back to a real dial.
func installFakeMySQLDialer() {
	installFakeMySQLDialOnce.Do(func() {
		drivermysql.RegisterDialContext("tcp", func(ctx context.Context, addr string) (net.Conn, error) {
			switch addr {
			case fakeMySQLAddr, fakeMySQLReplicaAddr:
				client, server := net.Pipe()
				go serveFakeMySQL(server)
				return client, nil
			default:
				var d net.Dialer
				return d.DialContext(ctx, "tcp", addr)
			}
		})
	})
}

// serveFakeMySQL speaks just enough of the MySQL text protocol for gorm's
// initial "SELECT VERSION()" query and the driver's "SET NAMES" preamble.
func serveFakeMySQL(conn net.Conn) {
	defer func() { _ = conn.Close() }()

	if err := writePacket(conn, 0, fakeHandshake()); err != nil {
		return
	}
	// The client handshake response is not authenticated.
	if _, _, err := readPacket(conn); err != nil {
		return
	}
	if err := writePacket(conn, 2, fakeOKPacket()); err != nil {
		return
	}

	for {
		payload, seq, err := readPacket(conn)
		if err != nil {
			return
		}
		if len(payload) == 0 {
			return
		}
		switch payload[0] {
		case 0x01: // COM_QUIT
			return
		case 0x03: // COM_QUERY
			query := strings.ToUpper(strings.TrimSpace(string(payload[1:])))
			if strings.HasPrefix(query, "SELECT VERSION()") {
				if err := writeVersionResult(conn, seq+1); err != nil {
					return
				}
				continue
			}
			if err := writePacket(conn, seq+1, fakeOKPacket()); err != nil {
				return
			}
		default: // COM_INIT_DB, COM_PING, COM_FIELD_LIST, ...
			if err := writePacket(conn, seq+1, fakeOKPacket()); err != nil {
				return
			}
		}
	}
}

func fakeHandshake() []byte {
	capabilities := uint32(0x00000001 | // CLIENT_LONG_PASSWORD
		0x00000004 | // CLIENT_LONG_FLAG
		0x00000008 | // CLIENT_CONNECT_WITH_DB
		0x00000200 | // CLIENT_PROTOCOL_41
		0x00002000 | // CLIENT_TRANSACTIONS
		0x00008000 | // CLIENT_SECURE_CONNECTION
		0x00020000 | // CLIENT_MULTI_RESULTS
		0x00080000) // CLIENT_PLUGIN_AUTH

	var b bytes.Buffer
	b.WriteByte(10) // protocol version
	b.WriteString("8.0.36\x00")
	_ = binary.Write(&b, binary.LittleEndian, uint32(1)) // connection id
	b.WriteString("abcdefgh")                            // auth-plugin-data part 1
	b.WriteByte(0)                                       // filler
	_ = binary.Write(&b, binary.LittleEndian, uint16(capabilities&0xffff))
	b.WriteByte(33) // utf8_general_ci
	_ = binary.Write(&b, binary.LittleEndian, uint16(0x0002))
	_ = binary.Write(&b, binary.LittleEndian, uint16(capabilities>>16))
	b.WriteByte(21) // auth-plugin-data length (20 + terminating NUL)
	b.Write(make([]byte, 10))
	b.WriteString("ijklmnopqrst") // auth-plugin-data part 2
	b.WriteByte(0)
	b.WriteString("mysql_native_password\x00")
	return b.Bytes()
}

func fakeOKPacket() []byte {
	return []byte{0x00, 0x00, 0x00, 0x02, 0x00, 0x00, 0x00}
}

func fakeEOFPacket() []byte {
	return []byte{0xfe, 0x00, 0x00, 0x02, 0x00}
}

func writeVersionResult(conn net.Conn, seq byte) error {
	// Column count.
	if err := writePacket(conn, seq, []byte{0x01}); err != nil {
		return err
	}
	seq++
	// Column definition.
	if err := writePacket(conn, seq, fakeColumnDef("VERSION()")); err != nil {
		return err
	}
	seq++
	if err := writePacket(conn, seq, fakeEOFPacket()); err != nil {
		return err
	}
	seq++
	// One text row: "8.0.36".
	if err := writePacket(conn, seq, append([]byte{6}, "8.0.36"...)); err != nil {
		return err
	}
	seq++
	return writePacket(conn, seq, fakeEOFPacket())
}

func fakeColumnDef(name string) []byte {
	var b bytes.Buffer
	for _, s := range []string{"def", "", "", "", name, ""} {
		b.WriteByte(byte(len(s) & 0xff))
		b.WriteString(s)
	}
	b.WriteByte(0x0c)
	_ = binary.Write(&b, binary.LittleEndian, uint16(33))  // charset
	_ = binary.Write(&b, binary.LittleEndian, uint32(255)) // column length
	b.WriteByte(0xfd)                                      // MYSQL_TYPE_VAR_STRING
	_ = binary.Write(&b, binary.LittleEndian, uint16(0))   // flags
	b.WriteByte(0)                                         // decimals
	b.Write([]byte{0x00, 0x00})                            // filler
	return b.Bytes()
}

func readPacket(r io.Reader) ([]byte, byte, error) {
	var header [4]byte
	if _, err := io.ReadFull(r, header[:]); err != nil {
		return nil, 0, err
	}
	length := int(header[0]) | int(header[1])<<8 | int(header[2])<<16
	payload := make([]byte, length)
	if _, err := io.ReadFull(r, payload); err != nil {
		return nil, 0, err
	}
	return payload, header[3], nil
}

func writePacket(w io.Writer, seq byte, payload []byte) error {
	header := []byte{byte(len(payload) & 0xff), byte((len(payload) >> 8) & 0xff), byte((len(payload) >> 16) & 0xff), seq}
	if _, err := w.Write(header); err != nil {
		return err
	}
	_, err := w.Write(payload)
	return err
}

func TestNewClientWithFakeServer(t *testing.T) {
	installFakeMySQLDialer()

	client, err := NewClient(&Config{
		Host:           "fake-mysql",
		Port:           3306,
		User:           "user",
		Password:       "pass",
		Database:       "app",
		MaxOpenConn:    4,
		MaxIdleConn:    2,
		MaxIdleTimeSec: 45,
	})
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	if client == nil || client.DB == nil {
		t.Fatal("NewClient returned an empty client")
	}

	sqlDB, err := client.DB.DB()
	if err != nil {
		t.Fatalf("DB(): %v", err)
	}
	if got := sqlDB.Stats().MaxOpenConnections; got != 4 {
		t.Fatalf("MaxOpenConnections = %d, want 4", got)
	}
	if err := sqlDB.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
}

func TestNewClientWithFakeReplica(t *testing.T) {
	installFakeMySQLDialer()

	client, err := NewClient(&Config{
		Host:             "fake-mysql",
		Port:             3306,
		User:             "user",
		Password:         "pass",
		Database:         "app",
		SlaveHost:        "fake-mysql-replica",
		SlavePort:        3306,
		SlaveUser:        "replica",
		SlavePassword:    "replica-pass",
		SlaveDatabase:    "app",
		DisableErrorHook: true,
	})
	if err != nil {
		t.Fatalf("NewClient with replica: %v", err)
	}

	sqlDB, err := client.DB.DB()
	if err != nil {
		t.Fatalf("DB(): %v", err)
	}
	if err := sqlDB.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
}
