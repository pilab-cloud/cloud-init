package cloudinit

import (
	"bytes"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"io"
	"sort"
	"strings"

	"github.com/kdomanski/iso9660"
	"golang.org/x/crypto/bcrypt"
	"gopkg.in/yaml.v3"
)

const VolumeName = "cidata"

type Interface struct {
	Address     string
	Gateway     string
	Nameservers []string
}

// Config represents a cloud-init configuration.
type Config struct {
	fqdn         string
	rootPassword string

	networkInterfaces map[string]Interface
	users             []User
	writeFiles        []WriteFile
	growpart          *GrowpartConfig
	enableGuestAgent  bool
	dataSourceType    string
	ec2Meta           *EC2Metadata
	gceMetadata       *GCEMetadata
}

func NewConfig() *Config {
	// Generate a random ID
	rb := make([]byte, 10)
	_, _ = rand.Read(rb)

	return &Config{
		fqdn:              fmt.Sprintf("vps-%x.pilab.cloud", rb),
		rootPassword:      "",
		users:             make([]User, 0),
		networkInterfaces: make(map[string]Interface),
		enableGuestAgent:  false,
	}
}

func NewEC2Config() *Config {
	c := NewConfig()
	c.dataSourceType = "ec2"
	c.ec2Meta = &EC2Metadata{}
	return c
}

func (c *Config) SetStaticInterfaceAddress(mac, addr, gateway string, ns ...string) {
	c.networkInterfaces[mac] = Interface{
		Address:     addr,
		Gateway:     gateway,
		Nameservers: ns,
	}
}

// EncryptPassword is a helper function to create a bcrypt password, for the /etc/shadow file.
// This is used when the users are defined in the config, with plaintext password.
func EncryptPassword(password string) string {
	// Generate a salt and hash the password using bcrypt.
	hash, err := bcrypt.GenerateFromPassword([]byte(password), bcrypt.DefaultCost)
	if err != nil {
		return "" //, fmt.Errorf("failed to hash password: %w", err)
	}

	// Return the hash as a string suitable for /etc/shadow.
	return fmt.Sprintf("%s", hash)
}

// AddUser adds a user to the cloud-init configuration. If the password is not
// already hashed, it will be hashed with MD5 hash.
func (c *Config) AddUser(user User) {
	if !strings.HasPrefix(user.Password, "$") {
		user.Password = EncryptPassword(user.Password)
	}

	c.users = append(c.users, user)
}

func (c *Config) SetRootPassword(password string) {
	c.rootPassword = password
}

func (c *Config) SetFQDN(fqdn string) {
	c.fqdn = fqdn
}

func (c *Config) EnableGuestAgent() {
	c.enableGuestAgent = true
}

// AddWriteFile appends a file entry to the cloud-init write_files section.
func (c *Config) AddWriteFile(wf WriteFile) {
	c.writeFiles = append(c.writeFiles, wf)
}

// ConfigureStorage configures cloud-init growpart for the given devices or mountpoints.
func (c *Config) ConfigureStorage(devices []string) {
	if len(devices) == 0 {
		c.growpart = nil
		return
	}
	copied := append([]string(nil), devices...)
	c.growpart = &GrowpartConfig{
		Mode:    "auto",
		Devices: copied,
	}
}

func (c *Config) GenerateMetadataContent() []byte {
	switch c.dataSourceType {
	case string(DataSourceEC2):
		meta := c.ec2Meta
		if meta == nil {
			meta = &EC2Metadata{}
		}
		data, _ := json.Marshal(meta)
		return data
	case string(DataSourceGCE):
		meta := c.gceMetadata
		if meta == nil {
			meta = &GCEMetadata{}
		}
		data, _ := json.Marshal(meta)
		return data
	default:
		hostAndDomain := strings.SplitN(c.fqdn, ".", 2)

		m := Metadata{
			InstanceID:    hostAndDomain[0],
			LocalHostname: c.fqdn,
		}

		buf := new(bytes.Buffer)
		_ = yaml.NewEncoder(buf).Encode(m)

		return buf.Bytes()
	}
}

func (c *Config) buildNetwork() *Network {
	if len(c.networkInterfaces) == 0 {
		return nil
	}

	macs := make([]string, 0, len(c.networkInterfaces))
	for mac := range c.networkInterfaces {
		macs = append(macs, mac)
	}
	sort.Strings(macs)

	configs := make([]NetworkConfig, 0, len(macs))
	for i, mac := range macs {
		iface := c.networkInterfaces[mac]
		configs = append(configs, NetworkConfig{
			Type:       NetworkConfigTypePhysical,
			Name:       fmt.Sprintf("eth%d", i),
			MACAddress: mac,
			Subnets: []Subnet{
				{
					Type:        SubnetTypeStatic,
					Address:     iface.Address,
					Gateway:     iface.Gateway,
					Nameservers: iface.Nameservers,
				},
			},
		})
	}

	return &Network{
		Version: 1,
		Config:  configs,
	}
}

func (c *Config) GenerateConfigContent() []byte {
	cc := new(CloudConfig)

	if len(c.users) > 0 {
		cc.Users = make([]*User, len(c.users))
		for i := range c.users {
			user := c.users[i]
			cc.Users[i] = &user
		}
	}

	if len(c.writeFiles) > 0 {
		cc.WriteFiles = make([]*WriteFile, len(c.writeFiles))
		for i := range c.writeFiles {
			wf := c.writeFiles[i]
			cc.WriteFiles[i] = &wf
		}
	}

	if c.growpart != nil {
		cc.Growpart = c.growpart
	}

	if netCfg := c.buildNetwork(); netCfg != nil {
		cc.Network = netCfg
	}

	if c.rootPassword != "" {
		cc.PasswordChange = PasswordChange{
			Expire: false,
			List:   []string{"root:" + c.rootPassword},
		}
	}

	buf := new(bytes.Buffer)

	// Write header
	buf.WriteString("#cloud-config\n")

	if c.enableGuestAgent {
		cc.PackageUpdate = true
		cc.Packages = append(cc.Packages, "qemu-guest-agent")
		cc.RunCommands = append(cc.RunCommands, "systemctl enable qemu-guest-agent --now")
	}

	// Write the rest of the data
	_ = yaml.NewEncoder(buf).Encode(cc)

	return buf.Bytes()
}

// WriteISO writes the cloud-init configuration to an ISO image.
func (c *Config) WriteISO(w io.Writer) error {
	switch c.dataSourceType {
	case string(DataSourceEC2):
		return c.writeEC2ISO(w)
	case string(DataSourceGCE):
		return c.writeGCEISO(w)
	default:
		return c.writeNoCloudISO(w)
	}
}

func (c *Config) writeNoCloudISO(w io.Writer) error {
	writer, err := iso9660.NewWriter()
	if err != nil {
		return fmt.Errorf("failed to create ISO writer: %w", err)
	}
	defer writer.Cleanup()

	if err := writer.AddFile(bytes.NewReader(c.GenerateMetadataContent()), "meta-data"); err != nil {
		return fmt.Errorf("failed to add meta-data: %w", err)
	}

	if err := writer.AddFile(bytes.NewReader(c.GenerateConfigContent()), "user-data"); err != nil {
		return fmt.Errorf("failed to add user-data: %w", err)
	}

	if netCfg := c.buildNetwork(); netCfg != nil {
		buf := new(bytes.Buffer)
		if err := yaml.NewEncoder(buf).Encode(NetworkConfigFile{Network: *netCfg}); err != nil {
			return fmt.Errorf("failed to marshal network-config: %w", err)
		}
		if err := writer.AddFile(bytes.NewReader(buf.Bytes()), "network-config"); err != nil {
			return fmt.Errorf("failed to add network-config: %w", err)
		}
	}

	if err := writer.WriteTo(w, VolumeName); err != nil {
		return fmt.Errorf("failed to write NoCloud ISO image: %w", err)
	}

	return nil
}

func (c *Config) writeEC2ISO(w io.Writer) error {
	writer, err := iso9660.NewWriter()
	if err != nil {
		return fmt.Errorf("failed to create ISO writer: %w", err)
	}
	defer writer.Cleanup()

	// EC2 expects metadata in JSON format
	metadataJSON, err := json.Marshal(c.ec2Meta)
	if err != nil {
		return fmt.Errorf("failed to marshal EC2 metadata: %w", err)
	}

	// EC2 specific paths
	if err := writer.AddFile(bytes.NewReader(metadataJSON), "ec2/latest/meta-data.json"); err != nil {
		return fmt.Errorf("failed to add EC2 metadata: %w", err)
	}

	if err := writer.AddFile(bytes.NewReader(c.GenerateConfigContent()), "ec2/latest/user-data"); err != nil {
		return fmt.Errorf("failed to add user-data: %w", err)
	}

	if len(c.networkInterfaces) > 0 {
		networkData := c.generateEC2NetworkConfig()
		if err := writer.AddFile(bytes.NewReader(networkData), "ec2/latest/network-data.json"); err != nil {
			return fmt.Errorf("failed to add network-data: %w", err)
		}
	}

	if err := writer.WriteTo(w, "ec2-seed"); err != nil {
		return fmt.Errorf("failed to write EC2 ISO image: %w", err)
	}

	return nil
}

func (c *Config) generateEC2NetworkConfig() []byte {
	// Convert our network config to EC2 format
	type ec2Network struct {
		Interfaces []struct {
			MACAddress string   `json:"mac"`
			IPAddress  string   `json:"ip"`
			Gateway    string   `json:"gateway"`
			DNS        []string `json:"dns"`
		} `json:"interfaces"`
	}

	net := ec2Network{
		Interfaces: make([]struct {
			MACAddress string   `json:"mac"`
			IPAddress  string   `json:"ip"`
			Gateway    string   `json:"gateway"`
			DNS        []string `json:"dns"`
		}, 0),
	}

	for mac, iface := range c.networkInterfaces {
		net.Interfaces = append(net.Interfaces, struct {
			MACAddress string   `json:"mac"`
			IPAddress  string   `json:"ip"`
			Gateway    string   `json:"gateway"`
			DNS        []string `json:"dns"`
		}{
			MACAddress: mac,
			IPAddress:  iface.Address,
			Gateway:    iface.Gateway,
			DNS:        iface.Nameservers,
		})
	}

	data, _ := json.Marshal(net)
	return data
}

func (c *Config) SetEC2Metadata(instanceID, az string, tags map[string]string) {
	if c.ec2Meta == nil {
		c.ec2Meta = &EC2Metadata{}
	}
	c.ec2Meta.InstanceID = instanceID
	c.ec2Meta.AvailabilityZone = az
	c.ec2Meta.Tags = tags
}
