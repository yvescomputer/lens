import Testing
@testable import Lens

@MainActor
struct AppLockTests {
    private func lock(answers: [Bool]) -> (AppLock, () -> Int) {
        let lock = AppLock()
        var remaining = answers
        var asked = 0
        lock.authenticate = { _ in
            asked += 1
            return remaining.isEmpty ? false : remaining.removeFirst()
        }
        lock.enabled = true
        return (lock, { asked })
    }

    @Test func asksOnceAfterLockingAndNotAgainAfterACancel() async {
        let (lock, asked) = self.lock(answers: [false])
        lock.lockIfNeeded()
        await lock.unlockAutomatically()
        #expect(lock.isLocked)
        #expect(lock.failure != nil)
        // Closing the system prompt makes the app active again; that must not ask again.
        await lock.unlockAutomatically()
        #expect(asked() == 1)
    }

    @Test func theButtonAsksAgainAndUnlocks() async {
        let (lock, asked) = self.lock(answers: [false, true])
        lock.lockIfNeeded()
        await lock.unlockAutomatically()
        await lock.unlock()
        #expect(!lock.isLocked)
        #expect(lock.failure == nil)
        #expect(asked() == 2)
    }

    @Test func returningFromTheBackgroundAsksAgain() async {
        let (lock, asked) = self.lock(answers: [false, true])
        lock.lockIfNeeded()
        await lock.unlockAutomatically()
        lock.lockIfNeeded()
        await lock.unlockAutomatically()
        #expect(!lock.isLocked)
        #expect(asked() == 2)
    }

    @Test func nothingHappensWhenTheLockIsOff() async {
        let (lock, asked) = self.lock(answers: [true])
        lock.enabled = false
        lock.lockIfNeeded()
        await lock.unlockAutomatically()
        #expect(!lock.isLocked)
        #expect(asked() == 0)
    }
}
