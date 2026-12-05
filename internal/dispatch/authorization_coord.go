package dispatch

import (
	"context"
	"fmt"
	"time"

	"github.com/LeeYudok/dok3orchestrator/internal/agents"
	"github.com/LeeYudok/dok3orchestrator/internal/board"
	"github.com/LeeYudok/dok3orchestrator/internal/identity"
)

func (d *Dispatcher) callAuthenticatedCoordinator(ctx context.Context, principal identity.Principal, args map[string]any) (any, error) {
	action, validAction := optionalString(args, "action")
	if !validAction {
		return nil, ErrToolForbidden
	}
	if action == "" {
		action = "status"
	}
	if action == "status" {
		lease, err := d.Board.GetCoordinator()
		if err != nil {
			return nil, err
		}
		return map[string]any{
			"coordinator": lease,
			"status":      board.CoordinatorStatus(lease, time.Now()),
		}, nil
	}
	if principal.Role == identity.RoleAdmin {
		return d.callAdminCoordinator(ctx, principal, action, args)
	}
	return d.callAgentCoordinator(ctx, principal, action, args)
}

func (d *Dispatcher) callAdminCoordinator(ctx context.Context, principal identity.Principal, action string, args map[string]any) (any, error) {
	ttl, err := parseLeaseTTL(args, action)
	if err != nil {
		return nil, err
	}
	switch action {
	case "assign":
		target := strArg(args, "to_agent", "")
		if !isRegisteredTarget(ctx, target) {
			d.recordAudit(principal, "coord.assign", target, "denied", 0, "unregistered target")
			return nil, ErrToolForbidden
		}
		lease, err := d.Board.AssignCoordinator(agents.User, target, strArg(args, "reason", ""), ttl, nil)
		d.auditCoordResult(principal, "coord.assign", target, lease.Term, err)
		return lease, err
	case "set_deputy":
		target := strArg(args, "to_agent", "")
		if target != "" && !isEligibleCoordinator(ctx, target, false) {
			d.recordAudit(principal, "coord.set_deputy", target, "denied", 0, "ineligible deputy")
			return nil, ErrToolForbidden
		}
		lease, err := d.Board.SetDeputy(agents.User, target, 0)
		d.auditCoordResult(principal, "coord.set_deputy", target, lease.Term, err)
		return lease, err
	case "set_succession":
		order := strSliceArg(args, "succession_order")
		for _, id := range order {
			if !isEligibleCoordinator(ctx, id, false) {
				d.recordAudit(principal, "coord.set_succession", id, "denied", 0, "ineligible succession candidate")
				return nil, ErrToolForbidden
			}
		}
		lease, err := d.Board.SetSuccessionOrder(agents.User, order)
		d.auditCoordResult(principal, "coord.set_succession", fmt.Sprintf("%d candidates", len(order)), lease.Term, err)
		return lease, err
	default:
		return nil, ErrToolForbidden
	}
}

func (d *Dispatcher) callAgentCoordinator(ctx context.Context, principal identity.Principal, action string, args map[string]any) (any, error) {
	agentID := principal.AgentID
	if !matchesPrincipal(args, "agent_id", agentID) {
		return nil, ErrToolForbidden
	}
	ttl, err := parseLeaseTTL(args, action)
	if err != nil {
		return nil, err
	}
	switch action {
	case "renew":
		term, err := parseExpectedTerm(args)
		if err != nil {
			return nil, err
		}
		lease, err := d.Board.RenewCoordinator(agentID, term, ttl)
		d.auditCoordResult(principal, "coord.renew", agentID, leaseTerm(lease, term), err)
		return lease, err
	case "handoff":
		return d.proposeAuthenticatedHandoff(ctx, principal, ttl, args)
	case "accept":
		return d.acceptAuthenticatedHandoff(ctx, principal, args)
	case "set_deputy":
		return d.setAuthenticatedDeputy(ctx, principal, args)
	case "succeed":
		return d.succeedAuthenticatedCoordinator(ctx, principal, ttl, args)
	default:
		// claim, force, assign, set_succession are denied for ordinary agents (#105, #107).
		return nil, ErrToolForbidden
	}
}

func (d *Dispatcher) proposeAuthenticatedHandoff(ctx context.Context, principal identity.Principal, ttl time.Duration, args map[string]any) (any, error) {
	term, err := parseExpectedTerm(args)
	if err != nil {
		return nil, err
	}
	target := strArg(args, "to_agent", "")
	if target == "" || !isEligibleCoordinator(ctx, target, false) {
		d.recordAudit(principal, "coord.handoff.propose", target, "denied", term, "ineligible handoff target")
		return nil, ErrToolForbidden
	}
	lease, err := d.Board.ProposeHandoff(principal.AgentID, target, term, strArg(args, "reason", ""), ttl, board.DefaultHandoffAcceptTTL)
	d.auditCoordResult(principal, "coord.handoff.propose", target, leaseTerm(lease, term), err)
	return lease, err
}

func (d *Dispatcher) acceptAuthenticatedHandoff(ctx context.Context, principal identity.Principal, args map[string]any) (any, error) {
	term, err := parseExpectedTerm(args)
	if err != nil {
		return nil, err
	}
	if !isEligibleCoordinator(ctx, principal.AgentID, false) {
		d.recordAudit(principal, "coord.handoff.accept", principal.AgentID, "denied", term, "ineligible recipient")
		return nil, ErrToolForbidden
	}
	lease, err := d.Board.AcceptHandoff(principal.AgentID, term)
	d.auditCoordResult(principal, "coord.handoff.accept", principal.AgentID, leaseTerm(lease, term), err)
	return lease, err
}

func (d *Dispatcher) setAuthenticatedDeputy(ctx context.Context, principal identity.Principal, args map[string]any) (any, error) {
	term, err := parseExpectedTerm(args)
	if err != nil {
		return nil, err
	}
	target := strArg(args, "to_agent", "")
	if target != "" && !isEligibleCoordinator(ctx, target, false) {
		d.recordAudit(principal, "coord.set_deputy", target, "denied", term, "ineligible deputy")
		return nil, ErrToolForbidden
	}
	lease, err := d.Board.SetDeputy(principal.AgentID, target, term)
	d.auditCoordResult(principal, "coord.set_deputy", target, leaseTerm(lease, term), err)
	return lease, err
}

func (d *Dispatcher) succeedAuthenticatedCoordinator(ctx context.Context, principal identity.Principal, ttl time.Duration, args map[string]any) (any, error) {
	term, err := parseExpectedTerm(args)
	if err != nil {
		return nil, err
	}
	lease, err := d.Board.SucceedCoordinator(principal.AgentID, term, ttl, strArg(args, "reason", ""), func(id string) bool {
		return isEligibleCoordinator(ctx, id, true)
	})
	d.auditCoordResult(principal, "coord.succeed", principal.AgentID, leaseTerm(lease, term), err)
	return lease, err
}

func (d *Dispatcher) callAuthenticatedRole(ctx context.Context, principal identity.Principal, args map[string]any) (any, error) {
	action := strArg(args, "action", "")
	target := strArg(args, "agent", "")
	if principal.Role == identity.RoleAdmin {
		res, err := d.callAgentRole(WithPrivilegedActor(ctx, agents.User), args)
		if action == "set" || action == "clear" {
			d.auditCoordResult(principal, "role."+action, target, 0, err)
		}
		return res, err
	}
	if action != "set" && action != "clear" {
		return nil, ErrToolForbidden
	}
	if !d.isActiveCoordinator(principal.AgentID) {
		return nil, ErrToolForbidden
	}
	res, err := d.callAgentRole(WithPrivilegedActor(ctx, principal.AgentID), args)
	d.auditCoordResult(principal, "role."+action, target, 0, err)
	return res, err
}

func (d *Dispatcher) isActiveCoordinator(agentID string) bool {
	if agentID == "" || d.Board == nil {
		return false
	}
	lease, err := d.Board.GetCoordinator()
	return err == nil && board.CoordinatorStatus(lease, time.Now()) == "active" && lease.Leader == agentID
}

func isRegisteredTarget(ctx context.Context, agentID string) bool {
	if agentID == "" || agentID == agents.User {
		return false
	}
	if _, ok := agents.Find(agentID); !ok {
		return false
	}
	if reg, ok := identity.RegistryFromContext(ctx); ok {
		return reg.HasActiveAgent(agentID, time.Now())
	}
	return true
}

func isEligibleCoordinator(ctx context.Context, agentID string, checkAvailability bool) bool {
	if agentID == "" || agentID == agents.User {
		return false
	}
	card, ok := agents.Find(agentID)
	if !ok || !card.CoordinatorCapable {
		return false
	}
	if checkAvailability && (card.Availability == "unavailable" || card.Availability == "limited") {
		return false
	}
	if reg, ok := identity.RegistryFromContext(ctx); ok {
		return reg.HasActiveAgent(agentID, time.Now())
	}
	return true
}

func (d *Dispatcher) recordAudit(principal identity.Principal, event, target, outcome string, term uint64, reason string) {
	if d.Board == nil {
		return
	}
	_ = d.Board.RecordAudit(board.AuditEntry{
		Event:     event,
		Actor:     principal.AgentID,
		SessionID: principal.SessionID,
		Target:    target,
		Outcome:   outcome,
		Term:      term,
		Reason:    reason,
	})
}

func (d *Dispatcher) auditCoordResult(principal identity.Principal, event, target string, term uint64, err error) {
	if err != nil {
		d.recordAudit(principal, event, target, "denied", term, err.Error())
		return
	}
	d.recordAudit(principal, event, target, "allowed", term, "")
}

func leaseTerm(lease board.CoordinatorLease, fallback uint64) uint64 {
	if lease.Term != 0 {
		return lease.Term
	}
	return fallback
}
