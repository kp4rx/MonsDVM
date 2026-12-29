package screen

import (
	"testing"
	"unsafe"
)

// Sizes from the kernel's drm_mode.h. They are part of the ioctl numbers.
func TestKernelStructSizes(t *testing.T) {
	for name, s := range map[string][2]uintptr{
		"drm_mode_card_res":      {unsafe.Sizeof(drmResources{}), 64},
		"drm_mode_get_connector": {unsafe.Sizeof(drmConnector{}), 80},
		"drm_mode_modeinfo":      {unsafe.Sizeof(drmMode{}), 68},
		"drm_mode_get_encoder":   {unsafe.Sizeof(drmEncoder{}), 20},
		"drm_mode_crtc":          {unsafe.Sizeof(drmCRTC{}), 104},
		"drm_mode_create_dumb":   {unsafe.Sizeof(drmCreateDumb{}), 32},
		"drm_mode_map_dumb":      {unsafe.Sizeof(drmMapDumb{}), 16},
		"drm_mode_fb_cmd":        {unsafe.Sizeof(drmFB{}), 28},
		"drm_mode_fb_dirty_cmd":  {unsafe.Sizeof(drmDirty{}), 24},
	} {
		if s[0] != s[1] {
			t.Errorf("%s is %d bytes, want %d", name, s[0], s[1])
		}
	}
}
