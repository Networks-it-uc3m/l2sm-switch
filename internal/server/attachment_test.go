package server

import (
	"context"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"os"
	"testing"

	"github.com/Networks-it-uc3m/l2sm-switch/internal/controller"
	pb "github.com/Networks-it-uc3m/l2sm-switch/pkg/attachmentpb"
	"github.com/vishvananda/netlink"
)

func TestAttachmentIdentity(t *testing.T) {
	for _, br := range []string{"br0", "br01", "1", "br10000", "br-1", "eth0"} {
		if _, err := spec("sw", &pb.Attachment{SwitchName: "sw", Owner: "owner", Bridge: br}); err == nil {
			t.Fatal(br)
		}
	}
	a, err := spec("sw", &pb.Attachment{SwitchName: "sw", Owner: "owner", Bridge: "br10"})
	if err != nil || a.port != 20010 {
		t.Fatal(a, err)
	}
	if _, err := spec("other", &pb.Attachment{SwitchName: "sw", Owner: "owner", Bridge: "br10"}); err == nil {
		t.Fatal("wrong switch")
	}
}

// Run only in a disposable network namespace with a private OVS database.
func TestIsolatedOVS(t *testing.T) {
	if os.Getenv("TALPA_ISOLATED_OVS") != "1" {
		t.Skip("requires isolated OVS")
	}
	ctx := context.Background()
	s := &server{Ctr: controller.NewSwitchManager("testsw", "node", false)}
	req := &pb.Attachment{SwitchName: "testsw", Owner: "owner-01", Bridge: "br7"}
	for i := 0; i < 3; i++ {
		state, err := s.Ensure(ctx, req)
		if err != nil || !state.Ready || state.Ofport != 20007 {
			t.Fatalf("ensure %d: %v %v", i, state, err)
		}
		if i == 1 {
			if _, err := ovs(ctx, "del-port", "testsw", "l2ned7"); err != nil {
				t.Fatal(err)
			}
		}
	}
	foreign := &pb.Attachment{SwitchName: "testsw", Owner: "other", Bridge: "br7"}
	if _, err := s.Detach(ctx, foreign); err == nil {
		t.Fatal("foreign detach")
	}
	if _, err := s.Ensure(ctx, foreign); err == nil {
		t.Fatal("foreign ensure")
	}
	for i := 0; i < 2; i++ {
		state, err := s.Detach(ctx, req)
		if err != nil || state.Present {
			t.Fatal(state, err)
		}
	}
	if _, err := netlink.LinkByName("br7"); err != nil {
		t.Fatal(err)
	}
}

// Requires a disposable network namespace. A legacy peer must remain intact
// while an adjacent bridge can be attached and removed by its actual owner.
func TestIsolatedLegacyPeer(t *testing.T) {
	if os.Getenv("TALPA_ISOLATED_OVS") != "1" {
		t.Skip("requires isolated OVS")
	}
	ctx := context.Background()
	srv := &server{Ctr: controller.NewSwitchManager("testsw", "node", false)}
	for _, name := range []string{"br1", "br2"} {
		if err := netlink.LinkAdd(&netlink.Bridge{LinkAttrs: netlink.LinkAttrs{Name: name}}); err != nil {
			t.Fatal(err)
		}
	}
	legacy := &netlink.Veth{LinkAttrs: netlink.LinkAttrs{Name: "lspeer7"}, PeerName: "ls4b27f7"}
	if err := netlink.LinkAdd(legacy); err != nil {
		t.Fatal(err)
	}
	br, err := netlink.LinkByName("br1")
	if err != nil {
		t.Fatal(err)
	}
	if err := netlink.LinkSetMaster(legacy, br); err != nil {
		t.Fatal(err)
	}
	req := &pb.Attachment{SwitchName: "testsw", Owner: "owner-02", Bridge: "br1"}
	for _, op := range []action{lookup, ensure, detach} {
		if _, err := srv.apply(ctx, req, op); status.Code(err) != codes.AlreadyExists || status.Convert(err).Message() != "legacy NED peer lspeer7 on br1 requires inventory" {
			t.Fatalf("operation %d: %v", op, err)
		}
	}
	req.Bridge = "br2"
	if s, err := srv.Ensure(ctx, req); err != nil || !s.Ready || s.Ofport != 20002 {
		t.Fatal(s, err)
	}
	if s, err := srv.Detach(ctx, req); err != nil || s.Present {
		t.Fatal(s, err)
	}
	after, err := netlink.LinkByName("lspeer7")
	if err != nil || after.Attrs().MasterIndex != br.Attrs().Index {
		t.Fatal("legacy peer disturbed", err)
	}
}
