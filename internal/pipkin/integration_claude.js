// Keep only a refresh signal. The authenticated CLI supplies the actual reading.
async function notify($) {
  const { platform, isHosted, isWorkspaceRemote } = await $.session.info()
  if (isHosted || isWorkspaceRemote) return
  const home = platform === 'windows' ? await $.env.get('USERPROFILE') : await $.env.get('HOME')
  const config = await $.env.get('CLAUDE_CONFIG_DIR')
  if (!home || (config && config.replaceAll('\\', '/').replace(/\/$/, '') !== home.replaceAll('\\', '/') + '/.claude')) return
  const dir = "PIPKIN_EVENT_DIR"
  const info = await $.fs.stat(dir)
  if (info.kind !== 'dir' || info.isLink) return
  const observed = Math.floor((await $.clock.now()) / 1000)
  const temp = dir + '/' + crypto.randomUUID() + '.tmp'
  try {
    await $.fs.write(temp, JSON.stringify({ observed }))
    await $.fs.rename(temp, dir + '/claude.json')
  } catch {
    await $.fs.remove(temp)
  }
}

export function register(on) {
  on('session.measure', { changed: 'rateLimits' }, async ($, e, next) => {
    try {
      await notify($)
    } catch {
      // An unavailable Pipkin cache must never interrupt Claude.
    }
    return next(e)
  })
}
