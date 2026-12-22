package controller

import (
	"fmt"
	"net"
	"net/netip"
	"os/exec"
	"regexp"
	"time"

	plsv1 "github.com/Networks-it-uc3m/l2sm-switch/api/v1"
	"github.com/Networks-it-uc3m/l2sm-switch/pkg/datapath"
	dp "github.com/Networks-it-uc3m/l2sm-switch/pkg/datapath"
	"github.com/Networks-it-uc3m/l2sm-switch/pkg/linuxif"
	"github.com/Networks-it-uc3m/l2sm-switch/pkg/ovs"
	"github.com/Networks-it-uc3m/l2sm-switch/pkg/utils"
)

type Controller struct {
	switchName string
	nodeName   string
	sudo       bool
}

func (ctr *Controller) GetNewPort(ifid dp.Ifid) (plsv1.Port, error) {
	vs, err := ovs.GetVirtualSwitch(ovs.WithName(ctr.switchName))
	if err != nil {

		return plsv1.Port{}, fmt.Errorf("could not get virtual switch. error: %v", err)
	}

	id, err := vs.GetNewPortId()
	if err != nil {
		return plsv1.Port{}, fmt.Errorf("could not get a new port id: %v", err)
	}
	p := ifid.Port(id)
	if linuxif.Exists(p) {
		// todo: give identity to the error so a recover process can be started
		return plsv1.Port{}, fmt.Errorf("error getting new port id. it looks like a talpa port is currently orphan.")
	}
	return plsv1.Port{Name: p, Id: &id}, nil
}

func (ctr *Controller) GetNodeName() string {
	return ctr.nodeName
}

func (ctr *Controller) GetSwitchName() string {
	return ctr.switchName
}

func NewSwitchManager(switchName, nodeName string, sudo bool) *Controller {

	return &Controller{switchName, nodeName, sudo}
}

func (ctr *Controller) ConfigureSwitch(controllerPort string, controllerIPs []string) (ovs.VirtualSwitch, error) {

	re := regexp.MustCompile(`\b(?:[0-9]{1,3}\.){3}[0-9]{1,3}\b`)

	controllers := []string{}

	for _, controllerIP := range controllerIPs {

		if !re.MatchString(controllerIP) {

			out, _ := exec.Command("host", controllerIP).Output()

			controllerIP = re.FindString(string(out))

		}
		cs := fmt.Sprintf("tcp:%s:%s", controllerIP, controllerPort)
		controllers = append(controllers, cs)
	}

	datapathId := datapath.GenerateID(ctr.switchName)

	var err error
	var vs ovs.VirtualSwitch

	_, err = ctr.getOvs()

	if err != nil {
		fmt.Println("Switch doesn't exist. Creating a new one.")
		vs, err = ctr.newOvs(
			ovs.WithController(controllers),
			ovs.WithProtocol("OpenFlow13"),
			ovs.WithDatapathId(datapathId),
		)

		return vs, err
	}

	vs, err = ctr.updateOvs(
		ovs.WithController(controllers),
		ovs.WithProtocol("OpenFlow13"),
		ovs.WithDatapathId(datapathId),
	)

	return vs, err
}

/*
*
Example:

	        {
	            "Name": "l2sm1",
	            "nodeIP": "10.1.14.53",
				"neighborNodes":["10.4.2.3","10.4.2.5"]
			}
*/
func (ctr *Controller) ConnectToNeighbors(node plsv1.Node) error {
	vxs := make([]plsv1.Vxlan, len(node.NeighborNodes))

	for _, neighIP := range node.NeighborNodes {
		vxID, err := utils.GenerateInterfaceName("vxlan-", fmt.Sprintf("%s%s", node.NodeIP, neighIP))
		if err != nil {
			return fmt.Errorf("error generating vxlan id: %v", err)
		}
		vxs = append(vxs, plsv1.Vxlan{VxlanId: vxID, LocalIp: node.NodeIP, RemoteIp: neighIP, UdpPort: plsv1.DEFAULT_VXLAN_PORT})

	}
	_, err := ctr.updateOvs(ovs.WithVxlans(vxs))

	if err != nil {
		return fmt.Errorf("could not create vxlans with neighbors %s", node.NeighborNodes)
	}

	fmt.Printf("Created vxlan with neighbors %s\n", node.NeighborNodes)

	return nil
}

// TODO: not finished the getVxlans method and getting localip
func (ctr *Controller) ConnectNewNeighbor(ip string) error {
	vs, _ := ctr.getOvs()
	vxs, _ := vs.GetVxlans()

	vxID, err := utils.GenerateInterfaceName("vxlan-", fmt.Sprintf("%s%s", "", ip))
	if err != nil {
		return fmt.Errorf("error generating vxlan id: %v", err)
	}
	vxs = append(vxs, plsv1.Vxlan{VxlanId: vxID, LocalIp: "", RemoteIp: ip, UdpPort: plsv1.DEFAULT_VXLAN_PORT})

	_, err = ctr.updateOvs(ovs.WithVxlans(vxs))

	if err != nil {
		return fmt.Errorf("could not create vxlans with neighbor %s", ip)
	}

	fmt.Printf("Created vxlan with neighbor %s\n", ip)

	return nil
}

/*
*
Example:

	{
	    "Nodes": [
	        {
	            "name": "l2sm1",
	            "nodeIP": "10.1.14.53"
	        },
	        {
	            "name": "l2sm2",
	            "nodeIP": "10.1.14.90"
	        }
	    ],
	    "Links": [
	        {
	            "endpointA": "l2sm1",
	            "endpointB": "l2sm2"
	        }
	    ]
	}
*/
func (ctr *Controller) CreateTopology(topology plsv1.Topology) error {

	nodeMap := make(map[string]string)
	for _, node := range topology.Nodes {
		var nodeIP string
		if parsedIP := net.ParseIP(node.NodeIP); parsedIP != nil {
			nodeIP = node.NodeIP
		} else {
			ips, err := resolveWithRetry(node.NodeIP, 300)
			if err != nil {
				fmt.Printf("Failed to resolve %s after retries: %v\n", node.NodeIP, err)
				continue
			}
			nodeIP = ips[0]
		}
		nodeMap[node.Name] = nodeIP
	}

	localIp := nodeMap[ctr.nodeName]

	vxs := []plsv1.Vxlan{}
	for _, link := range topology.Links {
		var remoteIp string
		switch ctr.nodeName {
		case link.EndpointNodeA:
			remoteIp = nodeMap[link.EndpointNodeB]
		case link.EndpointNodeB:
			remoteIp = nodeMap[link.EndpointNodeA]
		default:
			continue
		}
		vxID, _ := utils.GenerateInterfaceName("vxlan-", remoteIp)

		vxs = append(vxs, plsv1.Vxlan{VxlanId: vxID, LocalIp: localIp, RemoteIp: remoteIp, UdpPort: plsv1.DEFAULT_VXLAN_PORT})

	}
	_, err := ctr.updateOvs(ovs.WithVxlans(vxs))

	if err != nil {
		return fmt.Errorf("could not update existing switch %s. Provided Vxlans: %s. Error:%s", ctr.switchName, vxs, err)
	} else {
		fmt.Printf("Created topology %s.\n", vxs)
	}
	return nil

}

// func UpdateSwitch(bridge ovs.Bridge) error {

// }

func resolveWithRetry(host string, maxDelay int) ([]string, error) {
	for i := 1; i <= maxDelay; i = i * 2 {
		if i > maxDelay {
			i = maxDelay
		}
		fmt.Printf("Retrying service resolution for %s, next retry in: %ds\n", host, i)
		time.Sleep(time.Duration(i) * time.Second)

		ips, err := net.LookupHost(host)
		if err == nil && len(ips) > 0 {
			return ips, nil
		}
	}
	return nil, fmt.Errorf("unable to resolve host: %s", host)
}

func (ctr *Controller) AddPorts(ports []plsv1.Port) error {

	_, err := ctr.updateOvs(
		ovs.WithPorts(ports),
	)

	return err
}

func (ctr *Controller) AddProbingPort(ip netip.Prefix, ifid dp.Ifid) error {
	id := plsv1.RESERVED_PROBE_ID
	ports := []plsv1.Port{
		{
			Name:      ifid.Probe(id),
			Id:        &id,
			Internal:  true,
			IpAddress: &ip,
		},
	}
	_, err := ctr.updateOvs(
		ovs.WithPorts(ports),
	)

	return err
}

// AttachExistingInterfaces discovers current Linux interfaces and attaches matching
// names to the switch, skipping interfaces already managed by Talpa naming.
func (ctr *Controller) GetOrphanInterfaces(ifid dp.Ifid) ([]plsv1.Port, error) {

	ports := []plsv1.Port{}
	names, err := linuxif.ListNames()
	if err != nil {
		return ports, fmt.Errorf("could not list interfaces: %w", err)
	}

	return managedPorts(ifid, names), nil
}

func managedPorts(ifid dp.Ifid, names []string) []plsv1.Port {
	var ports []plsv1.Port
	for _, name := range names {
		if !ifid.IsManaged(name) {
			continue
		}

		id, kind, _, parseErr := datapath.Parse(name)
		if parseErr != nil || kind != dp.TypePort || id <= 0 || name != ifid.Port(id) {
			continue
		}
		ports = append(ports, plsv1.Port{Name: name, Id: &id})
	}

	return ports
}

// Wrapper for ovs.UpdateVirtualSwitch, including the default name and sudo option
func (ctr *Controller) updateOvs(opts ...func(*ovs.BridgeConf)) (ovs.VirtualSwitch, error) {
	allOpts := append([]func(*ovs.BridgeConf){
		ovs.WithName(ctr.switchName), ovs.WithSudo(ctr.sudo),
	}, opts...)

	return ovs.UpdateVirtualSwitch(allOpts...)
}

// Wrapper for ovs.UpdateVirtualSwitch, including the default name and sudo option
func (ctr *Controller) newOvs(opts ...func(*ovs.BridgeConf)) (ovs.VirtualSwitch, error) {
	allOpts := append([]func(*ovs.BridgeConf){
		ovs.WithName(ctr.switchName), ovs.WithSudo(ctr.sudo),
	}, opts...)

	return ovs.NewVirtualSwitch(allOpts...)
}

// Wrapper for ovs.UpdateVirtualSwitch, including the default name and sudo option
func (ctr *Controller) getOvs() (ovs.VirtualSwitch, error) {

	return ovs.GetVirtualSwitch(ovs.WithName(ctr.switchName), ovs.WithSudo(ctr.sudo))
}

// AddInterfaceToBridge creates a new veth pair, attaches one end to the specified bridge,
func (ctr *Controller) CreatePort(port plsv1.Port, spsEndBridge string) error {
	var err error
	// Generate unique interface names
	peerName := datapath.GeneratePeerName(port)

	// Create the veth pair
	err = linuxif.AddVethPair(port.Name, peerName)

	if err != nil {
		return fmt.Errorf("failed to create veth pair: %v", err)
	}

	err = linuxif.AddInterfaceToLinuxBridge(peerName, spsEndBridge)

	if err != nil {
		return fmt.Errorf("failed to add %s to bridge %s: %v", peerName, spsEndBridge, err)
	}

	return nil
}
