package transport

import (
	"encoding/json"
	"errors"
	"hash/maphash"
	"math"
	"strings"
)

// An agent sends its whole conversation with every request, and all but
// the end of it is what the request before already carried, byte for byte.
// Reading it all again each time is what makes a check take longer the
// longer a conversation gets. ExtractNewHistory reads only what a request
// adds: whoever calls it keeps, for each conversation, a list of Marks
// that say where each message ended and what was before it, and hands the
// list back with the next request.

// Mark is the end of one element of a conversation (a message, or an item
// of a Responses API input list) as a request carried it.
type Mark struct {
	// End is where the element ends, counted from the byte after the
	// list's opening bracket.
	End uint32
	// Items is how many tool calls and tool results the conversation
	// holds up to and including this element.
	Items uint32
	// Sum is a hash of everything from the end of the element before to
	// End: the element and what separates it from the one before. It is
	// another for an element of an "input" list than for the same bytes
	// in "messages", where they would be read differently.
	Sum uint64
}

// markSeed keys the hashes in Marks. It is drawn when the program starts
// and never leaves it, so nobody who writes a request can know which
// bytes would hash like those of an earlier message. (Who writes the
// request is the agent, which could leave a message out anyway; what the
// model answers is not checked here but before the agent gets it.)
var markSeed = maphash.MakeSeed()

// inputSalt tells the marks of an "input" list from those of "messages".
const inputSalt = 0x9e3779b97f4a7c15

// sumOf is the Sum of a mark for these bytes.
func sumOf(b []byte, input bool) uint64 {
	sum := maphash.Bytes(markSeed, b)
	if input {
		sum ^= inputSalt
	}
	return sum
}

// NewHistory is what ExtractNewHistory read from a request body.
type NewHistory struct {
	// History holds the tool calls and results of the elements after the
	// first Kept, numbered (Seq) as they are in the whole conversation,
	// and the request's tools. Its UserText is still the whole
	// conversation's.
	History *History
	// Trail says which of the lists of marks handed in covers the
	// longest start of this conversation, and Kept how many elements of
	// it: those are in this body unchanged and were not read again.
	// Trail is -1 and Kept 0 when no list covers even the first element.
	Trail, Kept int
	// Marks has one mark for each element after the first Kept. The
	// first Kept marks of the trail followed by these describe this body.
	Marks []Mark
}

// conversationKeys are the top-level keys of a request that this file
// gives a meaning to.
var conversationKeys = []string{"messages", "input", "tools", "functions"}

// ExtractNewHistory reads a request body like ExtractHistory, except that
// the elements at the start of the conversation that one of the trails
// covers are not read: only their bytes are hashed, to see that they are
// the ones the trail was made from.
//
// ok is false for a body this cannot be done with: one that is not a JSON
// object, one that could be read in two ways (a key twice, or spelled so
// that libraries disagree about it, or both "messages" and "input"
// lists), or one that breaks off. Read such a body with ExtractHistory.
func ExtractNewHistory(body []byte, trails ...[]Mark) (nh *NewHistory, ok bool) {
	if len(body) > math.MaxUint32 {
		return nil, false
	}
	nh = &NewHistory{History: &History{whole: body}, Trail: -1}
	h := nh.History

	var count [4]int
	lists := 0
	whole := walkObject(body, func(key string, at int) int {
		which := -1
		for i, name := range conversationKeys {
			if key == name {
				which = i
			} else if strings.EqualFold(key, name) {
				// encoding/json takes "Messages" for "messages", and
				// ExtractHistory reads with it. Leave it to that.
				return -1
			}
		}
		if which < 0 {
			return skipValue(body, at)
		}
		if count[which]++; count[which] > 1 {
			return -1
		}
		if which <= 1 && at < len(body) && body[at] == '[' {
			if lists++; lists > 1 {
				return -1
			}
			return nh.readList(body, at, key == "input", trails)
		}
		end := skipValue(body, at)
		if end < 0 {
			return -1
		}
		switch key {
		case "tools":
			h.Tools = body[at:end]
		case "functions":
			h.Functions = body[at:end]
		}
		return end
	})
	if !whole {
		return nil, false
	}
	return nh, true
}

// readList reads the conversation list that opens at body[at] and returns
// the index after it, or -1.
func (nh *NewHistory) readList(body []byte, at int, input bool, trails [][]Mark) int {
	start := at + 1
	for t, marks := range trails {
		if k := covered(body, start, marks, input); k > nh.Kept {
			nh.Trail, nh.Kept = t, k
		}
	}

	pos, seq := start, 0
	if nh.Kept > 0 {
		last := trails[nh.Trail][nh.Kept-1]
		pos, seq = start+int(last.End), int(last.Items)
	}

	// Find where each new element ends. They are decoded afterwards, all
	// in one go: one call of the decoder per element costs about twice as
	// much, and a conversation met for the first time is all new.
	first := nh.Kept == 0
	from, end := -1, -1
	for end < 0 {
		i := skipSpace(body, pos)
		if i >= len(body) {
			return -1
		}
		if body[i] == ']' {
			end = i + 1
			break
		}
		if !first {
			if body[i] != ',' {
				return -1
			}
			i = skipSpace(body, i+1)
		}
		first = false
		if from < 0 {
			from = i
		}
		e := skipValue(body, i)
		if e < 0 {
			return -1
		}
		nh.Marks = append(nh.Marks, Mark{End: uint32(e - start), Sum: sumOf(body[pos:e], input)})
		pos = e
	}
	if len(nh.Marks) == 0 {
		return end
	}

	// The new elements as a list of their own: the whole list when all of
	// it is new, else a copy of its end behind a bracket.
	list := body[at:end]
	if nh.Kept > 0 {
		list = append(append(make([]byte, 0, end-from+1), '['), body[from:end]...)
	}
	h := nh.History
	if input {
		items, ok := asArr(list)
		if !ok || len(items) != len(nh.Marks) {
			return -1
		}
		for i, raw := range items {
			h.addInputItem(raw, &seq)
			nh.Marks[i].Items = uint32(seq)
		}
		return end
	}
	var msgs []historyMessage
	if err := json.Unmarshal(list, &msgs); err != nil {
		// As in ExtractHistory: a field of the wrong type loses only
		// itself, anything else is not JSON.
		var typeErr *json.UnmarshalTypeError
		if !errors.As(err, &typeErr) {
			return -1
		}
	}
	if len(msgs) != len(nh.Marks) {
		return -1
	}
	for i := range msgs {
		h.addMessage(&msgs[i], &seq)
		nh.Marks[i].Items = uint32(seq)
	}
	return end
}

// covered returns how many of the marks, from the first on, describe the
// bytes of the list that starts at body[start].
func covered(body []byte, start int, marks []Mark, input bool) int {
	prev := 0
	for k, m := range marks {
		end := int(m.End)
		if end <= prev || start+end > len(body) || sumOf(body[start+prev:start+end], input) != m.Sum {
			return k
		}
		prev = end
	}
	return len(marks)
}
