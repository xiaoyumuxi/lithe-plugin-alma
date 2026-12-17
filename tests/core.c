#include <stdio.h>
#include <stdlib.h>
#include "lithe_core.h"

// Keep one Core runtime alive through activation, sync, refresh and shutdown.
int main(void) {
    char *line = NULL;
    size_t size = 0;
    while (getline(&line, &size, stdin) >= 0) {
        char *reply = lithe_core_execute_json(line);
        if (!reply) return 1;
        puts(reply);
        lithe_core_free_string(reply);
        fflush(stdout);
    }
    free(line);
    return 0;
}
