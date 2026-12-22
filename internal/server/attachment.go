package server

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"net"
	"os/exec"
	"regexp"
	"strconv"
	"strings"

	pb "github.com/Networks-it-uc3m/l2sm-switch/pkg/attachmentpb"
	"github.com/vishvananda/netlink"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// Keep NED ports separate from legacy sequential ports and the probe (1999).
// brN is exclusive per node in the L2S-M allocator. Stable numbering survives
// loss of the pod's OVS database, even if networks reconcile in another order.
type linkSpec struct {
	sw, bridge, owner, name, peer string
	port                          int
}

var legacyPeerPattern = regexp.MustCompile("^lspeer[0-9]+$")
var ownerPattern = regexp.MustCompile("^[a-zA-Z0-9_-]{1,96}$")

func spec(sw string, r *pb.Attachment) (linkSpec, error) {
	n, err := strconv.Atoi(strings.TrimPrefix(r.GetBridge(), "br"))
	if err != nil || n < 1 || n > 9999 || r.GetBridge() != fmt.Sprintf("br%d", n) || sw == "" || r.GetSwitchName() != sw || !ownerPattern.MatchString(r.GetOwner()) {
		return linkSpec{}, fmt.Errorf("invalid attachment identity or wrong NED switch")
	}
	digest := sha256.Sum256([]byte(r.Owner))
	return linkSpec{sw, r.Bridge, r.Owner, fmt.Sprintf("l2ned%d", n), fmt.Sprintf("lp%x", digest[:6]), 20000 + n}, nil
}

func ovs(ctx context.Context, args ...string) (string, error) {
	out, err := exec.CommandContext(ctx, "ovs-vsctl", append([]string{"--timeout=4"}, args...)...).CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("ovs-vsctl %v: %w: %s", args, err, out)
	}
	return strings.TrimSpace(string(out)), nil
}

func link(name string) (netlink.Link, error) {
	l, err := netlink.LinkByName(name)
	var missing netlink.LinkNotFoundError
	if errors.As(err, &missing) {
		return nil, nil
	}
	return l, err
}

type snapshot struct {
	local, peer, bridge netlink.Link
	ovs, ready          bool
}

// Veth creation can ignore IFLA_IFALIAS. The peer name and address are
// part of the atomic LinkAdd, so a crash before LinkSetAlias is recoverable.
func (a linkSpec) peerMAC() net.HardwareAddr {
	d := sha256.Sum256([]byte(a.owner))
	return net.HardwareAddr{2, d[6], d[7], d[8], d[9], d[10]}
}

func (a linkSpec) inspect(ctx context.Context) (snapshot, error) {
	var s snapshot
	if _, err := ovs(ctx, "br-exists", a.sw); err != nil {
		return s, err
	}
	var err error
	if s.local, err = link(a.name); err != nil {
		return s, err
	}
	if s.peer, err = link(a.peer); err != nil {
		return s, err
	}
	if s.bridge, err = link(a.bridge); err != nil {
		return s, err
	}
	if s.bridge != nil {
		links, err := netlink.LinkList()
		if err != nil {
			return s, err
		}
		for _, l := range links {
			if l.Attrs().MasterIndex == s.bridge.Attrs().Index && l.Type() == "veth" && legacyPeerPattern.MatchString(l.Attrs().Name) {
				return s, status.Errorf(codes.AlreadyExists, "legacy NED peer %s on %s requires inventory", l.Attrs().Name, a.bridge)
			}
		}
	}
	if s.local != nil || s.peer != nil {
		if s.local == nil || s.peer == nil || s.local.Type() != "veth" || s.peer.Type() != "veth" ||
			!bytes.Equal(s.peer.Attrs().HardwareAddr, a.peerMAC()) || (s.local.Attrs().Alias != "" && s.local.Attrs().Alias != "l2sm:"+a.owner) || s.local.Attrs().ParentIndex != s.peer.Attrs().Index || s.peer.Attrs().ParentIndex != s.local.Attrs().Index {
			return s, fmt.Errorf("foreign or incomplete veth pair on %s", a.bridge)
		}
		if m := s.peer.Attrs().MasterIndex; m != 0 && (s.bridge == nil || m != s.bridge.Attrs().Index) {
			return s, fmt.Errorf("peer belongs to another bridge")
		}
	}
	// Check even on an absent local link. An old port number may have been reused.
	names, err := ovs(ctx, "--data=bare", "--no-heading", "--columns=name", "find", "Interface", fmt.Sprintf("ofport=%d", a.port))
	if err != nil {
		return s, err
	}
	if names != "" && names != a.name {
		return s, fmt.Errorf("ofport %d already in use by %s", a.port, names)
	}
	id, err := ovs(ctx, "--if-exists", "get", "Interface", a.name, "external_ids:l2sm-owner")
	if err != nil {
		return s, err
	}
	// A missing map key can produce empty output with --if-exists.
	rows, err := ovs(ctx, "--if-exists", "get", "Interface", a.name, "_uuid")
	if err != nil {
		return s, err
	}
	if rows != "" {
		if strings.Trim(id, "\"") != a.owner {
			return s, fmt.Errorf("foreign OVS interface %s", a.name)
		}
		br, err := ovs(ctx, "iface-to-br", a.name)
		if err != nil {
			return s, err
		}
		if br != a.sw {
			return s, fmt.Errorf("interface belongs to switch %s", br)
		}
		s.ovs = true
	}
	up := func(l netlink.Link) bool { return l != nil && l.Attrs().Flags&net.FlagUp != 0 }
	s.ready = s.ovs && names == a.name && up(s.local) && s.local.Attrs().Alias == "l2sm:"+a.owner && up(s.peer) && up(s.bridge) && s.bridge.Type() == "bridge" && s.peer.Attrs().MasterIndex == s.bridge.Attrs().Index
	return s, nil
}

func (a linkSpec) ensure(ctx context.Context, s snapshot) error {
	if s.bridge == nil || s.bridge.Type() != "bridge" {
		return fmt.Errorf("missing Linux bridge %s", a.bridge)
	}
	if s.local == nil {
		v := &netlink.Veth{LinkAttrs: netlink.LinkAttrs{Name: a.name, Alias: "l2sm:" + a.owner}, PeerName: a.peer, PeerHardwareAddr: a.peerMAC()}
		if err := netlink.LinkAdd(v); err != nil {
			return err
		}
		var err error
		s, err = a.inspect(ctx)
		if err != nil {
			return err
		}
		if s.local == nil || s.bridge == nil {
			return fmt.Errorf("link disappeared during creation")
		}
	}
	if s.local.Attrs().Alias == "" {
		if err := netlink.LinkSetAlias(s.local, "l2sm:"+a.owner); err != nil {
			return err
		}
	}
	if s.peer.Attrs().MasterIndex == 0 {
		if err := netlink.LinkSetMaster(s.peer, s.bridge); err != nil {
			return err
		}
	}
	for _, l := range []netlink.Link{s.bridge, s.local, s.peer} {
		if l.Attrs().Flags&net.FlagUp == 0 {
			if err := netlink.LinkSetUp(l); err != nil {
				return err
			}
		}
	}
	_, err := ovs(ctx, "--may-exist", "add-port", a.sw, a.name, "--", "set", "Interface", a.name, "external_ids:l2sm-owner="+a.owner, fmt.Sprintf("ofport_request=%d", a.port))
	return err
}

func (a linkSpec) detach(ctx context.Context, s snapshot) error {
	if s.ovs {
		if _, err := ovs(ctx, "wait-until", "Interface", a.name, "external_ids:l2sm-owner="+a.owner, "--", "del-port", a.sw, a.name); err != nil {
			return err
		}
	}
	if s.local != nil {
		return netlink.LinkDel(s.local)
	}
	return nil
}

type action int

const (
	lookup action = iota
	ensure
	detach
)

func (srv *server) apply(ctx context.Context, r *pb.Attachment, op action) (*pb.State, error) {
	srv.mu.Lock()
	defer srv.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	a, err := spec(srv.Ctr.GetSwitchName(), r)
	if err != nil {
		return nil, err
	}
	s, err := a.inspect(ctx)
	if err != nil {
		return nil, err
	}
	if op == ensure && !s.ready || op == detach && (s.ovs || s.local != nil) {
		if op == ensure {
			err = a.ensure(ctx, s)
		} else {
			err = a.detach(ctx, s)
		}
		if err != nil {
			return nil, err
		}
		s, err = a.inspect(ctx)
		if err != nil {
			return nil, err
		}
	}
	present := s.ovs || s.local != nil
	if op == ensure && !s.ready || op == detach && present {
		return nil, fmt.Errorf("attachment %s has not converged", r.Owner)
	}
	return &pb.State{Present: present, Ready: s.ready, Ofport: int32(a.port)}, nil
}

func (s *server) Ensure(ctx context.Context, r *pb.Attachment) (*pb.State, error) {
	return s.apply(ctx, r, ensure)
}

func (s *server) Lookup(ctx context.Context, r *pb.Attachment) (*pb.State, error) {
	return s.apply(ctx, r, lookup)
}

func (s *server) Detach(ctx context.Context, r *pb.Attachment) (*pb.State, error) {
	return s.apply(ctx, r, detach)
}
