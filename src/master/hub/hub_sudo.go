package hub

import (
	"errors"
	"time"

	"golang.zx2c4.com/wireguard/src/core/wire"
)

const hubSudoAckTimeout = 20 * time.Second

// ErrSudoNoAck is reported when an agent is too old to understand TypeSudo.
var ErrSudoNoAck = errors.New("agent 未响应提权请求（版本过旧）")

// RequestSudo hands an operator password to one agent and waits for the answer.
// Only the agent that needs elevation gets it; nothing is persisted.
func (h *Hub) RequestSudo(nodeID string, cmd wire.SudoCmd) (wire.SudoAck, error) {
	s := h.shard(nodeID)
	s.mu.RLock()
	c := s.conns[nodeID]
	s.mu.RUnlock()
	if c == nil {
		return wire.SudoAck{}, ErrAgentOffline
	}
	c.sudoMu.Lock()
	defer c.sudoMu.Unlock()
	select {
	case <-c.sudoAck: // drop a stale ack from an earlier timed-out request
	default:
	}
	c.enqueue(c.frame(wire.TypeSudo, cmd.Marshal()))
	t := time.NewTimer(hubSudoAckTimeout)
	defer t.Stop()
	select {
	case a := <-c.sudoAck:
		return a, nil
	case <-c.ctx.Done():
		return wire.SudoAck{}, ErrAgentOffline
	case <-t.C:
		return wire.SudoAck{}, ErrSudoNoAck
	}
}

func (c *agentConn) deliverSudoAck(payload []byte) {
	var a wire.SudoAck
	if a.Unmarshal(payload) != nil {
		return
	}
	select {
	case c.sudoAck <- a:
	default:
	}
}
