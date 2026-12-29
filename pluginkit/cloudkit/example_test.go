package cloudkit_test

import (
	"context"
	"fmt"

	"github.com/nwverse/persona-extensions/pluginkit/cloudkit"
	"github.com/nwverse/persona/sdk/go/wire"
)

// linkOnly is the smallest provider: a vendor without a public API. Its servers come from the extension's settings,
// their state cannot be read, and the one thing it offers is the vendor's own page. It implements Adapter and nothing
// else, so the hub shows no power buttons, no offers and no delete for it.
type linkOnly struct {
	servers map[wire.CloudInstanceID]string // id → the vendor's https page of that server
}

func (l linkOnly) instance(id wire.CloudInstanceID) wire.CloudInstance {
	return wire.CloudInstance{Account: cloudkit.DefaultAccount, ID: id, State: wire.CloudInstanceStateUnknown,
		ConsoleURL: l.servers[id], Actions: []wire.CloudActionKind{wire.CloudActionKindConsole}}
}

func (l linkOnly) Instances(context.Context) ([]wire.CloudInstance, []string, error) {
	var out []wire.CloudInstance
	for id := range l.servers {
		out = append(out, l.instance(id))
	}
	return out, nil, nil
}

func (l linkOnly) Instance(_ context.Context, ref wire.CloudInstanceRef) (wire.CloudInstance, error) {
	if _, ok := l.servers[ref.ID]; !ok {
		return wire.CloudInstance{}, cloudkit.NotFound("No such server.")
	}
	return l.instance(ref.ID), nil
}

func (linkOnly) Action(context.Context, cloudkit.Action) (wire.CloudActionResult, error) {
	return wire.CloudActionResult{}, cloudkit.Unsupported("This vendor can only be opened in the browser.")
}

func (linkOnly) Snapshots(context.Context, wire.CloudInstanceRef) ([]wire.CloudSnapshot, error) {
	return nil, cloudkit.Unsupported("This vendor has no snapshots here.")
}

// A provider for a vendor that can only be opened at its own site: it lists the servers, opens their page, and
// answers unknown_method to every lifecycle call.
func ExampleProvider() {
	p := cloudkit.NewProvider(linkOnly{servers: map[wire.CloudInstanceID]string{"vps-1": "https://panel.example.com/vps/1"}},
		cloudkit.Options{ID: "example"})
	ctx := context.Background()
	list, _ := p.Instances(ctx, wire.CloudInstancesParams{Locale: "en"})
	fmt.Println(list.Instances[0].ID, list.Instances[0].State, list.Instances[0].Actions)

	res, _ := p.Action(ctx, wire.CloudActionParams{Locale: "en", Action: wire.CloudActionKindConsole, RequestID: "r1",
		Instance: wire.CloudInstanceRef{Account: cloudkit.DefaultAccount, ID: "vps-1"}})
	fmt.Println(res.Status, res.URL)

	_, err := p.Offers(ctx, wire.CloudOffersParams{Locale: "en"})
	fmt.Println(err)
	// Output:
	// vps-1 unknown [console]
	// done https://panel.example.com/vps/1
	// unknown method offers
}
