package io.relaymesh.agent

import java.util.concurrent.Executors
import java.util.concurrent.RejectedExecutionException
import java.util.concurrent.ScheduledThreadPoolExecutor
import java.util.concurrent.TimeUnit

/**
 * 串行执行器 + 时钟（#372 阶段 2）。监督者与会话的全部状态只在这一个线程上读写，所以不需要锁；
 * 超时、心跳、重试都是它上面的延迟任务。单测用手动推进的假实现，租约与超时的测试不靠真的等待
 * （与 Go 侧 exec 驱动注入假时钟是同一个思路）。
 */
interface PrivLoop {
    /** 单调时钟，毫秒。 */
    fun now(): Long

    /** 立即排入队尾（任意线程可调用）。 */
    fun post(task: () -> Unit)

    /** 延迟执行；返回的句柄可以取消。 */
    fun postDelayed(delayMs: Long, task: () -> Unit): Cancelable

    fun interface Cancelable {
        fun cancel()
    }
}

/** 会阻塞的活（探测、落地、清理：可能等 root 管理器的授权对话框几十秒）不能放在 [PrivLoop] 上，交给 worker。 */
fun interface PrivWorker {
    fun run(task: () -> Unit)
}

/** 真实的串行执行器。任务里抛出的异常交给 [onError]（不能让一个异常把整个循环线程带走）。 */
class ExecutorPrivLoop(private val onError: (Throwable) -> Unit = {}) : PrivLoop {
    private val ex = ScheduledThreadPoolExecutor(1) { r -> Thread(r, "priv-loop").apply { isDaemon = true } }
        .apply { removeOnCancelPolicy = true }

    override fun now(): Long = System.nanoTime() / 1_000_000

    override fun post(task: () -> Unit) {
        try {
            ex.execute { guarded(task) }
        } catch (_: RejectedExecutionException) {
            // 已经关闭：丢弃
        }
    }

    override fun postDelayed(delayMs: Long, task: () -> Unit): PrivLoop.Cancelable {
        val f = try {
            ex.schedule({ guarded(task) }, delayMs.coerceAtLeast(0), TimeUnit.MILLISECONDS)
        } catch (_: RejectedExecutionException) {
            return PrivLoop.Cancelable { }
        }
        return PrivLoop.Cancelable { f.cancel(false) }
    }

    fun shutdown() {
        ex.shutdownNow()
    }

    private fun guarded(task: () -> Unit) {
        try {
            task()
        } catch (t: Throwable) {
            onError(t)
        }
    }
}

/** 真实的 worker：单线程，任务串行（探测与落地不会交叠）。 */
class ExecutorPrivWorker : PrivWorker {
    private val ex = Executors.newSingleThreadExecutor { r -> Thread(r, "priv-worker").apply { isDaemon = true } }

    override fun run(task: () -> Unit) {
        try {
            ex.execute(task)
        } catch (_: RejectedExecutionException) {
        }
    }

    fun shutdown() {
        ex.shutdownNow()
    }
}
