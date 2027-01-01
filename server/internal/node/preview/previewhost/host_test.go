package previewhost_test

import (
	"testing"

	"github.com/nwverse/persona/server/internal/node/preview/local"
	"github.com/nwverse/persona/server/internal/node/preview/previewhost"
	"github.com/nwverse/persona/server/internal/node/screenport"
)

func TestHostExposesPreviewVideoFrameBridge(t *testing.T) {
	var hosts local.Hosts
	host := previewhost.New(nil, nil, nil, nil, &hosts)
	videoHost, ok := host.(screenport.PreviewVideoFrameBridgeHost)
	if !ok || videoHost.PreviewVideoFrameBridge() == nil {
		t.Fatal("preview host did not expose the preview video frame bridge")
	}
	if _, ok := host.(screenport.PreviewInputBridgeHost); !ok {
		t.Fatal("preview host lost the preview input bridge")
	}
}
