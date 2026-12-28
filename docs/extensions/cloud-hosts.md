# Choose which cloud regions to inspect

If Cloud Hosts lists EC2 instances but omits Lightsail or App Runner, check the region
lists for those services. They share AWS credentials, but each service has its own list.

Set **AWS regions (EC2)** for EC2. Add regions under Lightsail or App Runner only for
services you use. An empty list leaves that service unconfigured, even if EC2 uses the same region.

[Region settings](../../extensions/cloud-hosts/persona-extension.json) · [How providers are selected](../../extensions/cloud-hosts/app.go)
