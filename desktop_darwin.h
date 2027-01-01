#pragma once
#include <stdbool.h>
#include <stdint.h>
#include <stdlib.h>

typedef struct {
    int pid;
    uint32_t window, display;
    double x, y;
    int width, height, screen_width, screen_height;
} AHWindow;

bool ah_supported(void);
bool ah_has_screen(void);
bool ah_has_access(void);
char *ah_frontmost(void);
bool ah_focused(const char *bundle, AHWindow *out);
bool ah_empty_text_area(const char *bundle);
bool ah_visible(AHWindow w, int x, int y);
void *ah_screenshot(AHWindow w, int *length);

enum { AH_MOVE, AH_DOWN, AH_DRAG, AH_UP };
bool ah_mouse(AHWindow w, int action, int x, int y, int clicks);
bool ah_scroll(AHWindow w, int dx, int dy);
bool ah_key(AHWindow w, uint16_t code, bool shift, bool command, const uint16_t *text, int n);

// Owned by the caller. Contains control labels, never editable field values.
char *ah_controls(AHWindow w);

bool ah_text_focus(AHWindow w);

void *ah_indicator(int pid, int index, const char *title);
void ah_indicator_end(void *token);
// Returns 0 if unavailable before dispatch, 1 on success, -1 on uncertain delivery.
int ah_press(AHWindow w, int x, int y, const char *label);
