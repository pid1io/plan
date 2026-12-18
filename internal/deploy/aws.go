package deploy

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/pid1io/plan/config"
	"github.com/pid1io/plan/internal/engine"
	"github.com/pid1io/plan/internal/run"
	"github.com/pid1io/plan/internal/ui"
)

// AWS provisions an EC2 instance (Ubuntu 24.04) in the default VPC with a
// security group, Elastic IP and optional Route 53 record.
type AWS struct {
	c *config.Config

	keyName, sgID, instanceID, allocID, zoneID string
}

func (a *AWS) Name() string { return "AWS (" + a.c.AWS.Region + ")" }

// AWSCLI describes the aws CLI.
func AWSCLI(profile string) CLI {
	prof := []string{}
	if profile != "" {
		prof = []string{"--profile", profile}
	}
	return CLI{
		Bin:   "aws",
		Label: "AWS",
		Docs:  "https://docs.aws.amazon.com/cli/latest/userguide/getting-started-install.html",
		Install: map[string]string{
			"linux":   `curl -fsSL "https://awscli.amazonaws.com/awscli-exe-linux-$(uname -m).zip" -o /tmp/awscliv2.zip && cd /tmp && unzip -qo awscliv2.zip && sudo ./aws/install --update`,
			"darwin":  "brew install awscli",
			"windows": "winget install -e --id Amazon.AWSCLI",
		},
		Identity: func() (string, error) {
			return run.Out("aws", append([]string{"sts", "get-caller-identity", "--query", "Arn", "--output", "text"}, prof...)...)
		},
		Logins: []Login{
			{Label: "AWS IAM Identity Center / SSO (recommended)", Do: func() error { return awsSSOLogin(profile) }},
			{Label: "Access key ID + secret (IAM user)", Do: func() error { return awsAccessKeyLogin(prof) }},
			{Label: "Sign in with your console credentials in the browser (aws login)", Args: append([]string{"login"}, prof...)},
		},
	}
}

// awsAccessKeyLogin asks for an IAM user's access key itself (the secret
// hidden) and hands the answers to `aws configure` on stdin: never on the
// command line, and with clean prompts in the browser interface too.
func awsAccessKeyLogin(prof []string) error {
	ui.Info("Create an access key for an IAM user (not the root account): %s", "https://console.aws.amazon.com/iam/home#/users")
	id, err := ui.AskRequired("Access key ID (starts with AKIA)", "")
	if err != nil {
		return err
	}
	secret, err := ui.Secret("Secret access key")
	if err != nil {
		return err
	}
	region := ui.Ask("Default region", "us-east-1")
	ui.Creating("the AWS CLI's saved sign-in for this access key on this computer (in "+awsCredentialsPath()+
		", where the AWS CLI keeps it; you'll be offered to delete it when you're done)", ui.Free)
	answers := strings.Join([]string{id, secret, region, "json"}, "\n") + "\n"
	_, err = run.OutOpts(run.Opts{Stdin: strings.NewReader(answers)}, "aws", append([]string{"configure"}, prof...)...)
	if err == nil {
		name := "default"
		if len(prof) == 2 {
			name = prof[1]
		}
		savedKey = &savedAccessKey{profile: name, id: id}
	}
	return err
}

func (a *AWS) Preflight() error { return AWSCLI(a.c.AWS.Profile).Ensure() }

// aws runs an aws CLI command with region/profile and text output.
func (a *AWS) aws(args ...string) (string, error) {
	args = append(args, "--region", a.c.AWS.Region, "--output", "text")
	if a.c.AWS.Profile != "" {
		args = append(args, "--profile", a.c.AWS.Profile)
	}
	out, err := run.Out("aws", args...)
	if out == "None" {
		out = ""
	}
	return out, err
}

func (a *AWS) tags(resource string) string {
	return fmt.Sprintf("ResourceType=%s,Tags=[{Key=Name,Value=%s},{Key=ManagedBy,Value=deployablerepo},{Key=Environment,Value=%s}]",
		resource, a.c.Server.Name, a.c.Environment)
}

func (a *AWS) Steps(d *Deployment) []engine.Step {
	name := a.c.Server.Name
	a.keyName = name + "-key"
	ports := []int{22, 80, 443}
	steps := []engine.Step{
		{
			Name: "EC2 key pair " + a.keyName,
			Cost: ui.Free,
			Check: func() (engine.Status, string, error) {
				out, err := a.aws("ec2", "describe-key-pairs", "--filters", "Name=key-name,Values="+a.keyName, "--query", "KeyPairs[0].KeyName")
				if err != nil {
					return 0, "", err
				}
				if out != "" {
					return engine.Exists, "", nil
				}
				return engine.Missing, "import " + a.c.Server.SSHKey + ".pub", nil
			},
			Apply: func() error {
				_, err := a.aws("ec2", "import-key-pair", "--key-name", a.keyName, "--public-key-material", "fileb://"+a.c.Server.SSHKey+".pub",
					"--tag-specifications", a.tags("key-pair"))
				return err
			},
		},
		{
			Name: "security group " + name,
			Cost: ui.Free,
			Check: func() (engine.Status, string, error) {
				out, err := a.aws("ec2", "describe-security-groups", "--filters", "Name=group-name,Values="+name, "--query", "SecurityGroups[0].GroupId")
				if err != nil {
					return 0, "", err
				}
				if a.sgID = out; out != "" {
					return engine.Exists, out, nil
				}
				return engine.Missing, "in the default VPC", nil
			},
			Apply: func() error {
				out, err := a.aws("ec2", "create-security-group", "--group-name", name,
					"--description", "deployablerepo "+name, "--tag-specifications", a.tags("security-group"), "--query", "GroupId")
				if err != nil && strings.Contains(err.Error(), "VPCIdNotSpecified") {
					return fmt.Errorf("this region has no default VPC; create one with `aws ec2 create-default-vpc --region %s`: %w", a.c.AWS.Region, err)
				}
				a.sgID = out
				return err
			},
		},
		{
			Name: "security group rules (TCP 22, 80, 443 open)",
			Cost: ui.Free,
			Check: func() (engine.Status, string, error) {
				if a.sgID == "" {
					return engine.Missing, "", nil
				}
				missing, err := a.missingPorts(ports)
				if err != nil {
					return 0, "", err
				}
				if len(missing) == 0 {
					return engine.Exists, "", nil
				}
				return engine.Missing, fmt.Sprintf("open %v", missing), nil
			},
			Apply: func() error {
				missing, err := a.missingPorts(ports)
				if err != nil {
					return err
				}
				for _, p := range missing {
					ps := strconv.Itoa(p)
					if _, err := a.aws("ec2", "authorize-security-group-ingress", "--group-id", a.sgID,
						"--ip-permissions", "IpProtocol=tcp,FromPort="+ps+",ToPort="+ps+",IpRanges=[{CidrIp=0.0.0.0/0}],Ipv6Ranges=[{CidrIpv6=::/0}]"); err != nil {
						return err
					}
				}
				return nil
			},
		},
		{
			Name: "EC2 instance " + name + " (" + a.c.InstanceType() + ", Ubuntu 24.04 " + a.c.Server.Arch + ")",
			Cost: ui.Costs("billed by the second while it exists, at EC2's price for " + a.c.InstanceType()),
			Check: func() (engine.Status, string, error) {
				out, err := a.aws("ec2", "describe-instances",
					"--filters", "Name=tag:Name,Values="+name, "Name=instance-state-name,Values=pending,running,stopping,stopped",
					"--query", "Reservations[0].Instances[0].[InstanceId,State.Name]")
				if err != nil {
					return 0, "", err
				}
				f := strings.Fields(out)
				if len(f) == 2 {
					a.instanceID = f[0]
					if f[1] == "stopped" || f[1] == "stopping" {
						return engine.Always, f[0] + " is " + f[1] + "; will start it", nil
					}
					return engine.Exists, f[0], nil
				}
				return engine.Missing, "", nil
			},
			Apply: a.ensureInstance,
		},
		{
			Name: "Elastic IP for " + name,
			Cost: ui.Costs("about $3.60 a month, as every public IPv4 address on AWS is"),
			Check: func() (engine.Status, string, error) {
				out, err := a.aws("ec2", "describe-addresses", "--filters", "Name=tag:Name,Values="+name,
					"--query", "Addresses[0].[AllocationId,PublicIp,InstanceId]")
				if err != nil {
					return 0, "", err
				}
				f := strings.Fields(out)
				if len(f) >= 2 {
					a.allocID, d.Host = f[0], f[1]
					if len(f) == 3 && f[2] == a.instanceID && a.instanceID != "" {
						return engine.Exists, f[1], nil
					}
					return engine.Missing, f[1] + ": attach to the instance", nil
				}
				return engine.Missing, "static public address", nil
			},
			Apply: func() error {
				if a.allocID == "" {
					out, err := a.aws("ec2", "allocate-address", "--domain", "vpc", "--tag-specifications", a.tags("elastic-ip"), "--query", "[AllocationId,PublicIp]")
					if err != nil {
						return err
					}
					f := strings.Fields(out)
					if len(f) != 2 {
						return fmt.Errorf("unexpected allocate-address output %q", out)
					}
					a.allocID, d.Host = f[0], f[1]
				}
				_, err := a.aws("ec2", "associate-address", "--instance-id", a.instanceID, "--allocation-id", a.allocID, "--allow-reassociation")
				return err
			},
		},
	}
	if RuntimeSecrets(a.c) {
		steps = append([]engine.Step{a.roleStep()}, steps...)
		steps = insertAfter(steps, "EC2 instance ", a.roleAttachStep())
	}
	return steps
}

func (a *AWS) missingPorts(want []int) ([]int, error) {
	out, err := a.aws("ec2", "describe-security-groups", "--group-ids", a.sgID,
		"--query", "SecurityGroups[0].IpPermissions[?IpProtocol=='tcp'].[FromPort,ToPort]")
	if err != nil {
		return nil, err
	}
	open := map[int]bool{}
	for _, line := range strings.Split(out, "\n") {
		f := strings.Fields(line)
		if len(f) != 2 {
			continue
		}
		from, _ := strconv.Atoi(f[0])
		to, _ := strconv.Atoi(f[1])
		for p := from; p <= to && p-from < 70000; p++ {
			open[p] = true
		}
	}
	var missing []int
	for _, p := range want {
		if !open[p] {
			missing = append(missing, p)
		}
	}
	return missing, nil
}

func (a *AWS) ensureInstance() error {
	if a.instanceID != "" { // exists but stopped
		if _, err := a.aws("ec2", "start-instances", "--instance-ids", a.instanceID); err != nil {
			return err
		}
		_, err := a.aws("ec2", "wait", "instance-running", "--instance-ids", a.instanceID)
		return err
	}
	ami, err := a.aws("ssm", "get-parameter", "--name",
		"/aws/service/canonical/ubuntu/server/24.04/stable/current/"+a.c.Server.Arch+"/hvm/ebs-gp3/ami-id",
		"--query", "Parameter.Value")
	if err != nil {
		return fmt.Errorf("finding the Ubuntu 24.04 image: %w", err)
	}
	out, err := a.aws("ec2", "run-instances",
		"--image-id", ami,
		"--instance-type", a.c.InstanceType(),
		"--key-name", a.keyName,
		"--security-group-ids", a.sgID,
		"--block-device-mappings", fmt.Sprintf("DeviceName=/dev/sda1,Ebs={VolumeSize=%d,VolumeType=gp3}", a.c.Server.DiskGB),
		"--metadata-options", "HttpTokens=required",
		"--tag-specifications", a.tags("instance"), a.tags("volume"),
		"--query", "Instances[0].InstanceId")
	if err != nil {
		return err
	}
	a.instanceID = out
	_, err = a.aws("ec2", "wait", "instance-running", "--instance-ids", a.instanceID)
	return err
}

func (a *AWS) dnsStep(d *Deployment) engine.Step {
	dom := a.c.Domain
	fqdn := strings.TrimSuffix(dom.Name, ".") + "."
	return engine.Step{
		Name: "Route 53 A record " + dom.Name,
		Cost: ui.Free,
		Check: func() (engine.Status, string, error) {
			if a.zoneID == "" {
				out, err := a.aws("route53", "list-hosted-zones-by-name", "--dns-name", dom.Zone, "--max-items", "1", "--query", "HostedZones[0].[Name,Id]")
				if err != nil {
					return 0, "", err
				}
				f := strings.Fields(out)
				if len(f) != 2 || !strings.EqualFold(f[0], strings.TrimSuffix(dom.Zone, ".")+".") {
					return 0, "", fmt.Errorf("no Route 53 hosted zone for %s: create it (and point your registrar's nameservers at it), or set domain.dns to manual to manage DNS yourself", dom.Zone)
				}
				a.zoneID = strings.TrimPrefix(f[1], "/hostedzone/")
			}
			out, err := a.aws("route53", "list-resource-record-sets", "--hosted-zone-id", a.zoneID,
				"--query", "ResourceRecordSets[?Name=='"+fqdn+"' && Type=='A'].ResourceRecords[].Value")
			if err != nil {
				return 0, "", err
			}
			ip, err := d.recordIP()
			if err != nil {
				return 0, "", err
			}
			if ip != "" && strings.TrimSpace(out) == ip {
				return engine.Exists, ip, nil
			}
			return engine.Missing, "point at the server's address", nil
		},
		Apply: func() error {
			ip, err := d.recordIP()
			if err != nil {
				return err
			}
			batch := fmt.Sprintf(`{"Comment":"deployablerepo","Changes":[{"Action":"UPSERT","ResourceRecordSet":{"Name":%q,"Type":"A","TTL":300,"ResourceRecords":[{"Value":%q}]}}]}`, fqdn, ip)
			_, err = a.aws("route53", "change-resource-record-sets", "--hosted-zone-id", a.zoneID, "--change-batch", batch)
			return err
		},
	}
}
