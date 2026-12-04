//! Thin OS sync primitives. Windows: SRWLOCK + CONDITION_VARIABLE + Sleep. Linux: pthread mutex +
//! cond + usleep (libc; the Linux shell links libc for dlopen anyway). Zig 0.16 moved std's
//! blocking Mutex/Condition/sleep onto the std.Io runtime; these locks are held across wndproc/COM
//! (Windows) and GLib (Linux) callbacks, so the OS primitives are the honest fit.

const std = @import("std");
const builtin = @import("builtin");
const is_windows = builtin.os.tag == .windows;

extern "kernel32" fn AcquireSRWLockExclusive(*usize) callconv(.winapi) void;
extern "kernel32" fn ReleaseSRWLockExclusive(*usize) callconv(.winapi) void;
extern "kernel32" fn WakeConditionVariable(*usize) callconv(.winapi) void;
extern "kernel32" fn WakeAllConditionVariable(*usize) callconv(.winapi) void;
extern "kernel32" fn SleepConditionVariableSRW(*usize, *usize, u32, u32) callconv(.winapi) i32;
extern "kernel32" fn Sleep(u32) callconv(.winapi) void;
extern "c" fn usleep(usec: c_uint) c_int;

pub const Lock = if (is_windows) struct {
    srw: usize = 0,

    pub fn lock(l: *@This()) void {
        AcquireSRWLockExclusive(&l.srw);
    }

    pub fn unlock(l: *@This()) void {
        ReleaseSRWLockExclusive(&l.srw);
    }
} else struct {
    m: std.c.pthread_mutex_t = .{},

    pub fn lock(l: *@This()) void {
        _ = std.c.pthread_mutex_lock(&l.m);
    }

    pub fn unlock(l: *@This()) void {
        _ = std.c.pthread_mutex_unlock(&l.m);
    }
};

pub const Cond = if (is_windows) struct {
    cv: usize = 0,

    /// wait releases l, blocks until a wake, and re-acquires l.
    pub fn wait(c: *@This(), l: *Lock) void {
        _ = SleepConditionVariableSRW(&c.cv, &l.srw, 0xffffffff, 0);
    }

    pub fn signal(c: *@This()) void {
        WakeConditionVariable(&c.cv);
    }

    pub fn broadcast(c: *@This()) void {
        WakeAllConditionVariable(&c.cv);
    }
} else struct {
    cv: std.c.pthread_cond_t = .{},

    /// wait releases l, blocks until a wake, and re-acquires l.
    pub fn wait(c: *@This(), l: *Lock) void {
        _ = std.c.pthread_cond_wait(&c.cv, &l.m);
    }

    pub fn signal(c: *@This()) void {
        _ = std.c.pthread_cond_signal(&c.cv);
    }

    pub fn broadcast(c: *@This()) void {
        _ = std.c.pthread_cond_broadcast(&c.cv);
    }
};

pub fn sleepMs(ms: u32) void {
    if (is_windows) {
        Sleep(ms);
    } else {
        _ = usleep(@intCast(@as(u64, ms) * 1000));
    }
}
