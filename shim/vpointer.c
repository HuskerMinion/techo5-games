// vpointer: a virtual pointer in cage, for taps the add-on passes to RetroArch as a mouse (the C64's
// on-screen keyboard is pressed with it). It reads lines on stdin:
//
//   m X Y W H   move to (X, Y) in a W x H output
//   d           left button down
//   u           left button up
//
// and exits when stdin closes or the display goes away. Built by build.sh; run through the runtime's
// loader with WAYLAND_DISPLAY and XDG_RUNTIME_DIR set.
#define _POSIX_C_SOURCE 200809L
#include <linux/input-event-codes.h>
#include <stdint.h>
#include <stdio.h>
#include <string.h>
#include <time.h>
#include <wayland-client.h>

#include "wlr-virtual-pointer-unstable-v1-client-protocol.h"

static struct zwlr_virtual_pointer_manager_v1 *manager;
static struct wl_seat *seat;

static void global(void *data, struct wl_registry *reg, uint32_t name, const char *iface, uint32_t version) {
	(void)data;
	if (strcmp(iface, zwlr_virtual_pointer_manager_v1_interface.name) == 0) {
		manager = wl_registry_bind(reg, name, &zwlr_virtual_pointer_manager_v1_interface, 1);
	} else if (strcmp(iface, wl_seat_interface.name) == 0 && seat == NULL) {
		seat = wl_registry_bind(reg, name, &wl_seat_interface, version < 7 ? version : 7);
	}
}

static void global_remove(void *data, struct wl_registry *reg, uint32_t name) {
	(void)data, (void)reg, (void)name;
}

static const struct wl_registry_listener listener = {global, global_remove};

static uint32_t now_ms(void) {
	struct timespec t;
	clock_gettime(CLOCK_MONOTONIC, &t);
	return (uint32_t)(t.tv_sec * 1000 + t.tv_nsec / 1000000);
}

int main(void) {
	struct wl_display *d = wl_display_connect(NULL);
	if (d == NULL) {
		fprintf(stderr, "vpointer: no display\n");
		return 1;
	}
	struct wl_registry *reg = wl_display_get_registry(d);
	wl_registry_add_listener(reg, &listener, NULL);
	wl_display_roundtrip(d);
	if (manager == NULL) {
		fprintf(stderr, "vpointer: the display has no virtual pointers\n");
		return 1;
	}
	struct zwlr_virtual_pointer_v1 *p = zwlr_virtual_pointer_manager_v1_create_virtual_pointer(manager, seat);
	if (wl_display_roundtrip(d) < 0) {
		return 1;
	}
	char line[128];
	while (fgets(line, sizeof line, stdin) != NULL) {
		unsigned x, y, w, h;
		switch (line[0]) {
		case 'm':
			if (sscanf(line + 1, "%u %u %u %u", &x, &y, &w, &h) != 4 || w == 0 || h == 0 || x >= w || y >= h) {
				continue;
			}
			zwlr_virtual_pointer_v1_motion_absolute(p, now_ms(), x, y, w, h);
			break;
		case 'd':
			zwlr_virtual_pointer_v1_button(p, now_ms(), BTN_LEFT, WL_POINTER_BUTTON_STATE_PRESSED);
			break;
		case 'u':
			zwlr_virtual_pointer_v1_button(p, now_ms(), BTN_LEFT, WL_POINTER_BUTTON_STATE_RELEASED);
			break;
		default:
			continue;
		}
		zwlr_virtual_pointer_v1_frame(p);
		if (wl_display_flush(d) < 0) {
			return 1;
		}
	}
	zwlr_virtual_pointer_v1_destroy(p);
	wl_display_roundtrip(d);
	wl_display_disconnect(d);
	return 0;
}
