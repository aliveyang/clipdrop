#ifndef CLIPDROP_TRAY_DARWIN_H
#define CLIPDROP_TRAY_DARWIN_H

void clipdrop_tray_run(const void *iconBytes, int iconLen, int disabled, const char *tooltip);
void clipdrop_tray_set_status(const void *iconBytes, int iconLen, int disabled, const char *tooltip);
int  clipdrop_tray_notify(const char *title, const char *body);
void clipdrop_tray_stop(void);

#endif
