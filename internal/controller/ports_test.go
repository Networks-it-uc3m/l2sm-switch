package controller

import (
	dp "github.com/Networks-it-uc3m/l2sm-switch/pkg/datapath"
	"testing"
)

func TestManagedPorts(t *testing.T) {
	id := dp.NewIfId("br-abb58826")
	names := []string{"lo", "eth0", "lspeer1", id.Probe(1999), id.Port(0), id.Port(1) + "bad", "ls1b4491"}
	for i := 1; i <= 40; i++ {
		names = append(names, id.Port(i))
	}
	ports := managedPorts(id, names)
	if len(ports) != 40 {
		t.Fatalf("expected 40 ports, got %d", len(ports))
	}
	for i, p := range ports {
		if p.Name != id.Port(i+1) || *p.Id != i+1 {
			t.Fatalf("incorrect port %v", p)
		}
	}
}
