/* Test EIS server for CrossPointer (Guido Cauli <guido.cauli@gmail.com>).
 * usage: eis_server <socket-path> <sender|receiver>
 * sender:   the client sends input, we print what arrives.
 * receiver: we emit motion, button, scroll and keys to the client. */
#include <libeis.h>
#include <poll.h>
#include <stdio.h>
#include <unistd.h>
#include <string.h>
#include <time.h>

static uint64_t now_us(void) {
	struct timespec t; clock_gettime(CLOCK_MONOTONIC, &t);
	return (uint64_t)t.tv_sec * 1000000 + t.tv_nsec / 1000;
}

static struct eis_device *mkdev(struct eis_seat *seat) {
	struct eis_device *d = eis_seat_new_device(seat);
	eis_device_configure_name(d, "crosspointer-test");
	eis_device_configure_type(d, EIS_DEVICE_TYPE_VIRTUAL);
	eis_device_configure_capability(d, EIS_DEVICE_CAP_POINTER);
	eis_device_configure_capability(d, EIS_DEVICE_CAP_POINTER_ABSOLUTE);
	eis_device_configure_capability(d, EIS_DEVICE_CAP_BUTTON);
	eis_device_configure_capability(d, EIS_DEVICE_CAP_SCROLL);
	eis_device_configure_capability(d, EIS_DEVICE_CAP_KEYBOARD);
	struct eis_region *r = eis_device_new_region(d);
	eis_region_set_size(r, 1920, 1080);
	eis_region_set_offset(r, 0, 0);
	eis_region_add(r);
	eis_device_add(d);
	eis_device_resume(d);
	return d;
}

int main(int argc, char **argv) {
	if (argc < 3) return 2;
	int recv_mode = strcmp(argv[2], "receiver") == 0;
	int gate = argc > 3; /* wait for a byte on stdin before emitting (receiver) */
	struct eis *eis = eis_new(NULL);
	if (eis_setup_backend_socket(eis, argv[1]) != 0) { fprintf(stderr, "socket\n"); return 1; }
	printf("READY\n"); fflush(stdout);
	struct pollfd pf[2] = { { .fd = eis_get_fd(eis), .events = POLLIN }, { .fd = 0, .events = POLLIN } };
	struct eis_device *pending = NULL;
	int sent = 0;
	for (;;) {
		if (poll(pf, gate ? 2 : 1, 15000) <= 0) { printf("TIMEOUT\n"); return 1; }
		if (gate && (pf[1].revents & POLLIN)) { char b[16]; if (read(0, b, sizeof b) > 0) gate = 0; }
		if (pf[0].revents & POLLIN) eis_dispatch(eis);
		struct eis_event *e;
		while ((e = eis_get_event(eis))) {
			switch (eis_event_get_type(e)) {
			case EIS_EVENT_CLIENT_CONNECT: {
				struct eis_client *c = eis_event_get_client(e);
				printf("CLIENT %s %s\n", eis_client_get_name(c), eis_client_is_sender(c) ? "sender" : "receiver");
				eis_client_connect(c);
				struct eis_seat *s = eis_client_new_seat(c, "default");
				eis_seat_configure_capability(s, EIS_DEVICE_CAP_POINTER);
				eis_seat_configure_capability(s, EIS_DEVICE_CAP_POINTER_ABSOLUTE);
				eis_seat_configure_capability(s, EIS_DEVICE_CAP_BUTTON);
				eis_seat_configure_capability(s, EIS_DEVICE_CAP_SCROLL);
				eis_seat_configure_capability(s, EIS_DEVICE_CAP_KEYBOARD);
				eis_seat_add(s);
				break; }
			case EIS_EVENT_SEAT_BIND: {
				struct eis_device *d = mkdev(eis_event_get_seat(e));
				if (recv_mode && !sent) pending = d;
				break; }
			case EIS_EVENT_POINTER_MOTION:
				printf("MOTION %.2f %.2f\n", eis_event_pointer_get_dx(e), eis_event_pointer_get_dy(e)); break;
			case EIS_EVENT_POINTER_MOTION_ABSOLUTE:
				printf("ABS %.2f %.2f\n", eis_event_pointer_get_absolute_x(e), eis_event_pointer_get_absolute_y(e)); break;
			case EIS_EVENT_BUTTON_BUTTON:
				printf("BUTTON %u %d\n", eis_event_button_get_button(e), eis_event_button_get_is_press(e)); break;
			case EIS_EVENT_SCROLL_DISCRETE:
				printf("SCROLL %d %d\n", eis_event_scroll_get_discrete_dx(e), eis_event_scroll_get_discrete_dy(e)); break;
			case EIS_EVENT_KEYBOARD_KEY:
				printf("KEY %u %d\n", eis_event_keyboard_get_key(e), eis_event_keyboard_get_key_is_press(e)); break;
			case EIS_EVENT_CLIENT_DISCONNECT:
				printf("BYE\n"); fflush(stdout); return 0;
			default: break;
			}
			fflush(stdout);
			eis_event_unref(e);
		}
		if (pending && !gate) {
			struct eis_device *d = pending; pending = NULL; sent = 1;
			eis_device_start_emulating(d, 1);
			eis_device_pointer_motion(d, 5.5, -3.25);
			eis_device_frame(d, now_us());
			eis_device_button_button(d, 0x110, true);
			eis_device_frame(d, now_us());
			eis_device_button_button(d, 0x110, false);
			eis_device_frame(d, now_us());
			eis_device_scroll_discrete(d, 0, 120);
			eis_device_frame(d, now_us());
			eis_device_keyboard_key(d, 30, true);
			eis_device_frame(d, now_us());
			eis_device_keyboard_key(d, 30, false);
			eis_device_frame(d, now_us());
			eis_device_stop_emulating(d);
		}
	}
}
