package cloudinit_test

import (
	"bytes"
	"io"
	"os"
	"testing"

	"github.com/kdomanski/iso9660"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	cloudinit "go.pilab.hu/cloud/cloud-init"
	"gopkg.in/yaml.v3"
)

var TestUser = cloudinit.User{
	Name:           "nev3rkn0wn",
	Groups:         "sudo,wheel,admin,forestgump",
	Shell:          "/bin/bash",
	Sudo:           "ALL=(ALL) NOPASSWD:ALL",
	AuthorizedKeys: []string{"ssh-rsa AAAAB3NzaC1yc2EA... nn0wn@pm.me"},
	Password:       "ultrasecretpassword",
	LockPassword:   false,
}

func TestConfigMarshal(t *testing.T) {
	t.Cleanup(func() {
		t.Log("Cleaning up")

		_ = os.Remove("cloud-config.yaml")
		_ = os.Remove("meta-data")
	})

	cc := cloudinit.CloudConfig{
		Users: []*cloudinit.User{
			&TestUser,
		},
		PasswordChange: cloudinit.PasswordChange{
			Expire: true,
			List: []string{
				"test:asd",
			},
		},
	}

	bb := new(bytes.Buffer)
	_, _ = bb.WriteString("#cloud-config\n")

	_ = yaml.NewEncoder(bb).Encode(cc)

	t.Log("Config", bb.String())

	require.True(t, bytes.HasPrefix(bb.Bytes(), []byte("#cloud-config\n")))
	var decoded cloudinit.CloudConfig
	require.NoError(t, yaml.Unmarshal(bb.Bytes(), &decoded))
	require.Len(t, decoded.Users, 1)
	require.Equal(t, TestUser.Name, decoded.Users[0].Name)
	require.True(t, decoded.PasswordChange.Expire)
	require.Equal(t, []string{"test:asd"}, decoded.PasswordChange.List)
	bb.Reset()

	bb = new(bytes.Buffer)
	_ = yaml.NewEncoder(bb).Encode(cloudinit.Metadata{
		InstanceID:    "testinstance",
		LocalHostname: "testinstance.testdomain",
	})
	var meta cloudinit.Metadata
	require.NoError(t, yaml.Unmarshal(bb.Bytes(), &meta))
	require.Equal(t, "testinstance", meta.InstanceID)
	require.Equal(t, "testinstance.testdomain", meta.LocalHostname)
}

func TestNewCloudInitConfig(t *testing.T) {
	t.Cleanup(func() {
		t.Log("Cleaning up")

		_ = os.Remove("cloud-init.iso")
	})

	c := cloudinit.NewConfig()
	c.SetRootPassword("rootpassword")
	c.SetFQDN("testinstance.newdomain.com")

	c.AddUser(TestUser)

	c.SetStaticInterfaceAddress("c2:da:53:50:4d:61", "195.199.213.137/27", "195.199.213.254", "8.8.8.8", "8.8.4.4")

	c.SetEC2Metadata("i-01234567890abcdef0", "us-east-1a", map[string]string{"project": "my-project", "env": "prod"})

	_ = c.GenerateMetadataContent()
	_ = c.GenerateConfigContent()

	t.Log("Creating cloud-init.iso")
	f, err := os.Create("cloud-init.iso")
	require.NoError(t, err)
	require.NoError(t, c.WriteISO(f))
	require.NoError(t, f.Close())

	assert.FileExists(t, "cloud-init.iso")

	isoFile, err := os.Open("cloud-init.iso")
	require.NoError(t, err)
	defer isoFile.Close()

	img, err := iso9660.OpenImage(isoFile)
	require.NoError(t, err)

	label, err := img.Label()
	require.NoError(t, err)
	assert.Equal(t, cloudinit.VolumeName, label)

	root, err := img.RootDir()
	require.NoError(t, err)
	children, err := root.GetChildren()
	require.NoError(t, err)

	files := make(map[string]string, len(children))
	for _, child := range children {
		data, err := io.ReadAll(child.Reader())
		require.NoError(t, err)
		files[child.Name()] = string(data)
	}
	assert.Contains(t, files["meta-data"], "instance-id: testinstance")
	assert.Contains(t, files["user-data"], "#cloud-config")
	assert.Contains(t, files["network-config"], "c2:da:53:50:4d:61")

	t.Log("Test successful")
}

func TestCloudInitConfigWriteFiles(t *testing.T) {
	c := cloudinit.NewConfig()
	c.AddWriteFile(cloudinit.WriteFile{
		Path:        "/etc/myapp/config.json",
		Content:     `{"env":"prod"}`,
		Permissions: "0640",
		Owner:       "root:root",
	})

	content := c.GenerateConfigContent()
	assert.Contains(t, string(content), "write_files:")
	assert.Contains(t, string(content), "/etc/myapp/config.json")
	assert.Contains(t, string(content), "permissions: \"0640\"")
}

func TestCloudInitStorageConfig(t *testing.T) {
	c := cloudinit.NewConfig()

	c.ConfigureStorage([]string{"/", "/dev/vda1"})

	content := c.GenerateConfigContent()
	assert.Contains(t, string(content), "growpart:")
	assert.Contains(t, string(content), "/dev/vda1")
}
