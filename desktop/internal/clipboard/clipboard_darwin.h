#ifndef CLIPDROP_CLIPBOARD_DARWIN_H
#define CLIPDROP_CLIPBOARD_DARWIN_H

int clipdrop_pb_write_text(const char *utf8, int length);
int clipdrop_pb_read_text(char **outBuf, int *outLen);
int clipdrop_pb_write_files(const char **paths, int count);
int clipdrop_is_screen_locked(void);

#endif
