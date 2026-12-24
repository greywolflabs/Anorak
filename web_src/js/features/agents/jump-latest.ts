// LatestMark is where the reader is in a task's chat: at its end, and whether anything arrived since they left it
export type LatestMark = {atEnd: boolean, unread: boolean};

export const scrolledTo = (m: LatestMark, atEnd: boolean): LatestMark => ({atEnd, unread: !atEnd && m.unread});

export const arrived = (m: LatestMark): LatestMark => (m.atEnd ? m : {...m, unread: true});

// jumpButton says whether Jump to latest shows, and with its dot
export const jumpButton = (m: LatestMark) => ({shown: !m.atEnd, dot: !m.atEnd && m.unread});
