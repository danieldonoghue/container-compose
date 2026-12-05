//go:build integration

package runtime

import (
	"context"

	"github.com/danieldonoghue/container-compose/internal/validate"
)

// ImageDelete is only for the integration tests: they must remove the images that they build. The
// build tag keeps it out of the release binary.
func (a *Apple) ImageDelete(ctx context.Context, ref string) error {
	if err := validate.ImageRef(ref); err != nil {
		return err
	}
	_, err := a.run(ctx, []string{"image", "delete", ref})
	return err
}
