package fork

import (
	"context"
	"errors"
	"fmt"
)

// memorySeqBase mirrors the host convention that memory rows live in a seq
// range disjoint from protocol rows.
const memorySeqBase = int64(1_000_000_000_000)

var errBoom = errors.New("boom")

// memStore is an in-memory Store used by the fork tests. It assigns IDs from a
// single counter across both origins, like snowflake IDs, so the memory
// boundary comparison is meaningful.
type memStore struct {
	sessions map[string]*Session
	protocol map[string][]Message
	memory   map[string][]Message

	seqProtocol map[string]int64
	seqMemory   map[string]int64
	lastRead    map[string]int64
	softDeleted []string

	nextMessageID int64
	nextSessionID int64

	protocolAppends      int
	memoryAppends        int
	failProtocolAppendAt int
	failMemoryAppendAt   int
	failSetLastRead      bool
}

func newMemStore() *memStore {
	return &memStore{
		sessions:    make(map[string]*Session),
		protocol:    make(map[string][]Message),
		memory:      make(map[string][]Message),
		seqProtocol: make(map[string]int64),
		seqMemory:   make(map[string]int64),
		lastRead:    make(map[string]int64),
	}
}

func (s *memStore) seedSession(id, ownerID, title, modelName, systemPrompt string) {
	s.sessions[id] = &Session{
		ID:           id,
		OwnerID:      ownerID,
		Title:        title,
		Model:        modelName,
		SystemPrompt: systemPrompt,
		State:        StateActive,
	}
}

// seedProtocol appends a source protocol row and returns its generated ID.
func (s *memStore) seedProtocol(sessionID string, msg Message) string {
	s.nextMessageID++
	msg.ID = fmt.Sprintf("%016d", s.nextMessageID)
	msg.SessionID = sessionID
	msg.Origin = OriginChat
	s.seqProtocol[sessionID]++
	msg.Seq = s.seqProtocol[sessionID]
	s.protocol[sessionID] = append(s.protocol[sessionID], msg)
	return msg.ID
}

// seedMemory appends a source memory row and returns its generated ID.
func (s *memStore) seedMemory(sessionID string, msg Message) string {
	s.nextMessageID++
	msg.ID = fmt.Sprintf("%016d", s.nextMessageID)
	msg.SessionID = sessionID
	msg.Origin = OriginMemory
	if s.seqMemory[sessionID] < memorySeqBase {
		s.seqMemory[sessionID] = memorySeqBase
	} else {
		s.seqMemory[sessionID]++
	}
	msg.Seq = s.seqMemory[sessionID]
	s.memory[sessionID] = append(s.memory[sessionID], msg)
	return msg.ID
}

func (s *memStore) protocolRows(sessionID string) []Message {
	return append([]Message(nil), s.protocol[sessionID]...)
}

func (s *memStore) memoryRows(sessionID string) []Message {
	return append([]Message(nil), s.memory[sessionID]...)
}

func (s *memStore) GetSession(_ context.Context, ownerID, sessionID string) (*Session, error) {
	session, ok := s.sessions[sessionID]
	if !ok || session.OwnerID != ownerID {
		return nil, ErrConversationNotFound
	}
	copy := *session
	return &copy, nil
}

func (s *memStore) GetProtocolRows(_ context.Context, sessionID string) ([]Message, error) {
	return s.protocolRows(sessionID), nil
}

func (s *memStore) GetMemoryRows(_ context.Context, sessionID string) ([]Message, error) {
	return s.memoryRows(sessionID), nil
}

func (s *memStore) CreateSession(_ context.Context, session *Session) (string, error) {
	s.nextSessionID++
	id := fmt.Sprintf("branch-%d", s.nextSessionID)
	copy := *session
	copy.ID = id
	session.ID = id
	s.sessions[id] = &copy
	return id, nil
}

func (s *memStore) AppendProtocol(_ context.Context, sessionID string, msg *Message) (int64, error) {
	s.protocolAppends++
	if s.failProtocolAppendAt > 0 && s.protocolAppends == s.failProtocolAppendAt {
		return 0, errBoom
	}
	s.nextMessageID++
	msg.ID = fmt.Sprintf("%016d", s.nextMessageID)
	s.seqProtocol[sessionID]++
	msg.Seq = s.seqProtocol[sessionID]
	msg.SessionID = sessionID
	msg.Origin = OriginChat
	s.protocol[sessionID] = append(s.protocol[sessionID], *msg)
	return msg.Seq, nil
}

func (s *memStore) AppendMemory(_ context.Context, sessionID string, msg *Message) (int64, error) {
	s.memoryAppends++
	if s.failMemoryAppendAt > 0 && s.memoryAppends == s.failMemoryAppendAt {
		return 0, errBoom
	}
	s.nextMessageID++
	msg.ID = fmt.Sprintf("%016d", s.nextMessageID)
	if s.seqMemory[sessionID] < memorySeqBase {
		s.seqMemory[sessionID] = memorySeqBase
	} else {
		s.seqMemory[sessionID]++
	}
	msg.Seq = s.seqMemory[sessionID]
	msg.SessionID = sessionID
	msg.Origin = OriginMemory
	s.memory[sessionID] = append(s.memory[sessionID], *msg)
	return msg.Seq, nil
}

func (s *memStore) SoftDelete(_ context.Context, sessionID string) error {
	s.softDeleted = append(s.softDeleted, sessionID)
	delete(s.sessions, sessionID)
	delete(s.protocol, sessionID)
	delete(s.memory, sessionID)
	delete(s.seqProtocol, sessionID)
	delete(s.seqMemory, sessionID)
	return nil
}

func (s *memStore) SetLastRead(_ context.Context, sessionID string, seq int64) error {
	if s.failSetLastRead {
		return errBoom
	}
	s.lastRead[sessionID] = seq
	return nil
}
