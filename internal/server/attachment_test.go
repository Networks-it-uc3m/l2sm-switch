package server

import (
	"context"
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
