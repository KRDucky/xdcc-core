// SPDX-License-Identifier: GPL-3.0-or-later

package proto

// MaxMessageLen is the longest IRC message, without tags or CRLF, in bytes.
const MaxMessageLen = 510

// MaxTagSectionLen is the longest IRCv3 tag section, including the leading '@'
// and the trailing space, in bytes.
const MaxTagSectionLen = 8191

// MaxLineLen is the longest inbound line, without CRLF, in bytes.
const MaxLineLen = MaxTagSectionLen + MaxMessageLen

// maxParams is the most parameters an IRC message may carry.
const maxParams = 15
