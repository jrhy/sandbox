#include <errno.h>
#include <grp.h>
#include <limits.h>
#include <pwd.h>
#include <spawn.h>
#include <stdarg.h>
#include <stdint.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <sys/types.h>
#include <unistd.h>

#define INTERPOSE(replacement, replacee)                                      \
    __attribute__((used)) static struct {                                     \
        const void *replacement;                                              \
        const void *replacee;                                                 \
    } _interpose_##replacee                                                   \
        __attribute__((section("__DATA,__interpose"))) = {                    \
            (const void *)(unsigned long)&replacement,                        \
            (const void *)(unsigned long)&replacee,                           \
    }

extern uid_t getuid(void);
extern gid_t getgid(void);
extern int gethostname(char *, size_t);
extern int getgroups(int, gid_t *);
extern struct group *getgrgid(gid_t);
extern struct group *getgrnam(const char *);
extern int getgrgid_r(gid_t, struct group *, char *, size_t, struct group **);
extern int getgrnam_r(const char *, struct group *, char *, size_t,
                      struct group **);
extern struct group *getgrent(void);
extern void setgrent(void);
extern void endgrent(void);
extern int32_t getgrouplist_2(const char *, gid_t, gid_t **);
extern char **environ;

typedef int (*execve_fn)(const char *, char *const[], char *const[]);
typedef int (*execvp_fn)(const char *, char *const[]);
typedef int (*posix_spawn_fn)(pid_t *, const char *,
    const posix_spawn_file_actions_t *, const posix_spawnattr_t *,
    char *const[], char *const[]);

static execve_fn real_execve;
static execvp_fn real_execvp;
static posix_spawn_fn real_posix_spawn;
static posix_spawn_fn real_posix_spawnp;

static char anon_home[1024];
static struct passwd anon_pw;
static struct group anon_gr;
static int pwent_done;
static int grent_done;

static void
init_state(void)
{
    const char *home = getenv("HOME");

    if (home == NULL || home[0] != '/' || strlen(home) >= sizeof(anon_home)) {
        _exit(125);
    }
    strcpy(anon_home, home);

    memset(&anon_pw, 0, sizeof(anon_pw));
    anon_pw.pw_name = "sandbox";
    anon_pw.pw_passwd = "*";
    anon_pw.pw_uid = getuid();
    anon_pw.pw_gid = getgid();
    anon_pw.pw_class = "";
    anon_pw.pw_gecos = "Sandbox";
    anon_pw.pw_dir = anon_home;
    anon_pw.pw_shell = "/bin/sh";

    memset(&anon_gr, 0, sizeof(anon_gr));
    anon_gr.gr_name = "sandbox";
    anon_gr.gr_passwd = "*";
    anon_gr.gr_gid = getgid();
}

__attribute__((constructor)) static void
anon_identity_init(void)
{
    init_state();
    // __interpose deliberately leaves references inside this image bound to
    // libSystem, so these are the original functions rather than our wrappers.
    real_execve = execve;
    real_execvp = execvp;
    real_posix_spawn = posix_spawn;
    real_posix_spawnp = posix_spawnp;
}

static const char *
anon_system_path(const char *path, char *buf, size_t buflen)
{
    const char *shim_dir = getenv("SB_ANONYMOUS_SHIM_DIR");
    const char *name;
    int written;

    if (path == NULL || shim_dir == NULL || shim_dir[0] != '/') {
        return path;
    }
    if (strncmp(path, "/bin/", 5) == 0) {
        name = path + 5;
    } else if (strncmp(path, "/usr/bin/", 9) == 0) {
        name = path + 9;
    } else {
        return path;
    }
    if (name[0] == '\0' || strchr(name, '/') != NULL) {
        return path;
    }
    written = snprintf(buf, buflen, "%s/%s", shim_dir, name);
    if (written < 0 || (size_t)written >= buflen || access(buf, X_OK) != 0) {
        return path;
    }
    return buf;
}

static int
anon_execve(const char *path, char *const argv[], char *const envp[])
{
    char mapped[PATH_MAX];

    if (real_execve == NULL) {
        errno = ENOSYS;
        return -1;
    }
    return real_execve(anon_system_path(path, mapped, sizeof(mapped)), argv, envp);
}

static int
anon_execv(const char *path, char *const argv[])
{
    return anon_execve(path, argv, environ);
}

static int
anon_execvp(const char *file, char *const argv[])
{
    if (file != NULL && strchr(file, '/') != NULL) {
        return anon_execv(file, argv);
    }
    if (real_execvp == NULL) {
        errno = ENOSYS;
        return -1;
    }
    return real_execvp(file, argv);
}

static int
anon_execl(const char *path, const char *arg, ...)
{
    char **argv = NULL;
    size_t count = 0;
    size_t capacity = 0;
    va_list ap;
    int result;

    va_start(ap, arg);
    for (const char *next = arg; ; next = va_arg(ap, const char *)) {
        if (count + 1 >= capacity) {
            size_t new_capacity = capacity == 0 ? 8 : capacity * 2;
            char **grown = realloc(argv, new_capacity * sizeof(*argv));
            if (grown == NULL) {
                va_end(ap);
                free(argv);
                return -1;
            }
            argv = grown;
            capacity = new_capacity;
        }
        argv[count++] = (char *)next;
        if (next == NULL) {
            break;
        }
    }
    va_end(ap);
    result = anon_execv(path, argv);
    free(argv);
    return result;
}

static int
anon_execlp(const char *file, const char *arg, ...)
{
    char **argv = NULL;
    size_t count = 0;
    size_t capacity = 0;
    va_list ap;
    int result;

    va_start(ap, arg);
    for (const char *next = arg; ; next = va_arg(ap, const char *)) {
        if (count + 1 >= capacity) {
            size_t new_capacity = capacity == 0 ? 8 : capacity * 2;
            char **grown = realloc(argv, new_capacity * sizeof(*argv));
            if (grown == NULL) {
                va_end(ap);
                free(argv);
                return -1;
            }
            argv = grown;
            capacity = new_capacity;
        }
        argv[count++] = (char *)next;
        if (next == NULL) {
            break;
        }
    }
    va_end(ap);
    result = anon_execvp(file, argv);
    free(argv);
    return result;
}

static int
anon_execle(const char *path, const char *arg, ...)
{
    char **argv = NULL;
    char *const *envp;
    size_t count = 0;
    size_t capacity = 0;
    va_list ap;
    int result;

    va_start(ap, arg);
    for (const char *next = arg; ; next = va_arg(ap, const char *)) {
        if (count + 1 >= capacity) {
            size_t new_capacity = capacity == 0 ? 8 : capacity * 2;
            char **grown = realloc(argv, new_capacity * sizeof(*argv));
            if (grown == NULL) {
                va_end(ap);
                free(argv);
                return -1;
            }
            argv = grown;
            capacity = new_capacity;
        }
        argv[count++] = (char *)next;
        if (next == NULL) {
            break;
        }
    }
    envp = va_arg(ap, char *const *);
    va_end(ap);
    result = anon_execve(path, argv, envp);
    free(argv);
    return result;
}

static int
anon_posix_spawn(pid_t *pid, const char *path,
    const posix_spawn_file_actions_t *actions, const posix_spawnattr_t *attr,
    char *const argv[], char *const envp[])
{
    char mapped[PATH_MAX];

    if (real_posix_spawn == NULL) {
        return ENOSYS;
    }
    return real_posix_spawn(pid, anon_system_path(path, mapped, sizeof(mapped)),
        actions, attr, argv, envp);
}

static int
anon_posix_spawnp(pid_t *pid, const char *file,
    const posix_spawn_file_actions_t *actions, const posix_spawnattr_t *attr,
    char *const argv[], char *const envp[])
{
    char mapped[PATH_MAX];

    if (real_posix_spawnp == NULL) {
        return ENOSYS;
    }
    return real_posix_spawnp(pid,
        anon_system_path(file, mapped, sizeof(mapped)), actions, attr, argv,
        envp);
}

static struct passwd *
anon_getpwuid(uid_t uid)
{
    return uid == getuid() ? &anon_pw : NULL;
}

static struct passwd *
anon_getpwnam(const char *name)
{
    return name != NULL && strcmp(name, "sandbox") == 0 ? &anon_pw : NULL;
}

static int
anon_getpwuid_r(uid_t uid, struct passwd *pw, char *buf, size_t n,
                struct passwd **out)
{
    size_t used = 0;
    size_t len;

    if (out != NULL) {
        *out = NULL;
    }
    if (uid != getuid() || pw == NULL || buf == NULL || n == 0 || out == NULL) {
        return 0;
    }

    *pw = anon_pw;
#define COPY_FIELD(field, value)                                             \
    do {                                                                      \
        len = strlen(value) + 1;                                              \
        if (used + len > n) {                                                 \
            return ERANGE;                                                    \
        }                                                                     \
        memcpy(buf + used, value, len);                                       \
        pw->field = buf + used;                                               \
        used += len;                                                          \
    } while (0)
    COPY_FIELD(pw_name, "sandbox");
    COPY_FIELD(pw_passwd, "*");
    COPY_FIELD(pw_class, "");
    COPY_FIELD(pw_gecos, "Sandbox");
    COPY_FIELD(pw_dir, anon_home);
    COPY_FIELD(pw_shell, "/bin/sh");
#undef COPY_FIELD

    *out = pw;
    return 0;
}

static int
anon_getpwnam_r(const char *name, struct passwd *pw, char *buf, size_t n,
                struct passwd **out)
{
    uid_t uid = name != NULL && strcmp(name, "sandbox") == 0
        ? getuid()
        : (uid_t)-1;
    return anon_getpwuid_r(uid, pw, buf, n, out);
}

static void
anon_setpwent(void)
{
    pwent_done = 0;
}

static struct passwd *
anon_getpwent(void)
{
    if (pwent_done) {
        return NULL;
    }
    pwent_done = 1;
    return &anon_pw;
}

static void
anon_endpwent(void)
{
    pwent_done = 1;
}

static struct group *
anon_getgrgid(gid_t gid)
{
    return gid == getgid() ? &anon_gr : NULL;
}

static struct group *
anon_getgrnam(const char *name)
{
    return name != NULL && strcmp(name, "sandbox") == 0 ? &anon_gr : NULL;
}

static int
anon_getgrgid_r(gid_t gid, struct group *gr, char *buf, size_t n,
                struct group **out)
{
    size_t used = 0;
    size_t len;

    if (out != NULL) {
        *out = NULL;
    }
    if (gid != getgid() || gr == NULL || buf == NULL || n == 0 || out == NULL) {
        return 0;
    }

    *gr = anon_gr;
#define COPY_FIELD(field, value)                                             \
    do {                                                                      \
        len = strlen(value) + 1;                                              \
        if (used + len > n) {                                                 \
            return ERANGE;                                                    \
        }                                                                     \
        memcpy(buf + used, value, len);                                       \
        gr->field = buf + used;                                               \
        used += len;                                                          \
    } while (0)
    COPY_FIELD(gr_name, "sandbox");
    COPY_FIELD(gr_passwd, "*");
#undef COPY_FIELD

    used = (used + sizeof(char *) - 1) & ~(sizeof(char *) - 1);
    if (used + sizeof(char *) > n) {
        return ERANGE;
    }
    gr->gr_mem = (char **)(buf + used);
    gr->gr_mem[0] = NULL;
    *out = gr;
    return 0;
}

static int
anon_getgrnam_r(const char *name, struct group *gr, char *buf, size_t n,
                struct group **out)
{
    gid_t gid = name != NULL && strcmp(name, "sandbox") == 0
        ? getgid()
        : (gid_t)-1;
    return anon_getgrgid_r(gid, gr, buf, n, out);
}

static void
anon_setgrent(void)
{
    grent_done = 0;
}

static struct group *
anon_getgrent(void)
{
    if (grent_done) {
        return NULL;
    }
    grent_done = 1;
    return &anon_gr;
}

static void
anon_endgrent(void)
{
    grent_done = 1;
}

static int
anon_getgroups(int size, gid_t *list)
{
    (void)size;
    (void)list;
    return 0;
}

static int
anon_getgrouplist(const char *user, int basegid, int *groups, int *count)
{
    (void)basegid;
    if (user == NULL || strcmp(user, "sandbox") != 0 || count == NULL) {
        return -1;
    }
    if (groups == NULL || *count < 1) {
        *count = 1;
        return -1;
    }
    groups[0] = (int)getgid();
    *count = 1;
    return 0;
}

static int32_t
anon_getgrouplist_2(const char *user, gid_t basegid, gid_t **groups)
{
    (void)basegid;
    if (user == NULL || strcmp(user, "sandbox") != 0 || groups == NULL) {
        return -1;
    }
    *groups = malloc(sizeof(gid_t));
    if (*groups == NULL) {
        return -1;
    }
    (*groups)[0] = getgid();
    return 1;
}

static char *
anon_getlogin(void)
{
    return "sandbox";
}

static int
anon_getlogin_r(char *name, size_t len)
{
    const char value[] = "sandbox";

    if (name == NULL || len < sizeof(value)) {
        return ERANGE;
    }
    memcpy(name, value, sizeof(value));
    return 0;
}

static int
anon_gethostname(char *name, size_t len)
{
    const char value[] = "sandbox";

    if (name == NULL || len == 0) {
        errno = EINVAL;
        return -1;
    }
    if (len < sizeof(value)) {
        memcpy(name, value, len);
        name[len - 1] = '\0';
        return 0;
    }
    memcpy(name, value, sizeof(value));
    return 0;
}

INTERPOSE(anon_getpwuid, getpwuid);
INTERPOSE(anon_getpwnam, getpwnam);
INTERPOSE(anon_getpwuid_r, getpwuid_r);
INTERPOSE(anon_getpwnam_r, getpwnam_r);
INTERPOSE(anon_setpwent, setpwent);
INTERPOSE(anon_getpwent, getpwent);
INTERPOSE(anon_endpwent, endpwent);
INTERPOSE(anon_getgrgid, getgrgid);
INTERPOSE(anon_getgrnam, getgrnam);
INTERPOSE(anon_getgrgid_r, getgrgid_r);
INTERPOSE(anon_getgrnam_r, getgrnam_r);
INTERPOSE(anon_setgrent, setgrent);
INTERPOSE(anon_getgrent, getgrent);
INTERPOSE(anon_endgrent, endgrent);
INTERPOSE(anon_getgroups, getgroups);
INTERPOSE(anon_getgrouplist, getgrouplist);
INTERPOSE(anon_getgrouplist_2, getgrouplist_2);
INTERPOSE(anon_getlogin, getlogin);
INTERPOSE(anon_getlogin_r, getlogin_r);
INTERPOSE(anon_gethostname, gethostname);
INTERPOSE(anon_execv, execv);
INTERPOSE(anon_execve, execve);
INTERPOSE(anon_execvp, execvp);
INTERPOSE(anon_execl, execl);
INTERPOSE(anon_execlp, execlp);
INTERPOSE(anon_execle, execle);
INTERPOSE(anon_posix_spawn, posix_spawn);
INTERPOSE(anon_posix_spawnp, posix_spawnp);
