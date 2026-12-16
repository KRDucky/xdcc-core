# SPDX-License-Identifier: GPL-3.0-or-later
# M11 sender logic inside irssi (autorun script, started by entry.py).
#
# Connects (raw log to /out), joins CHANNEL, waits until TARGET is in CHANNEL,
# then runs irssi's own /DCC SEND (with -passive for MODE=passive). DCC RESUME
# is left to irssi's DCC code. "resend" from TARGET re-runs the send; "quit"
# from TARGET or TIMEOUT_S ends the session. Events go to /out/events.log, the
# final state to /out/status.txt.
use strict;
use warnings;
use Irssi;
use Time::HiRes qw(time);

our $VERSION = '1.0';
our %IRSSI = (name => 'm11_sender', authors => 'xdcc-core M11', license => 'GPL-3.0-or-later',
              description => 'M11 DCC sender');

my %E = map { $_ => $ENV{$_} } qw(IRC_HOST IRC_PORT NICK CHANNEL TARGET FILE MODE DCC_IP DCC_PORTS TIMEOUT_S);
my %S = (connected => 0, joined => 0, offers => 0, done => 0, t0 => time(), join_at => 0);
my $server;

sub event {
    my ($kind, $detail) = @_;
    open(my $f, '>>', '/out/events.log') or return;
    printf $f "%.3f %s %s\n", time(), $kind, $detail // '';
    close($f);
}

sub finish {
    my ($result, $reason) = @_;
    return if $S{done};
    $S{done} = 1;
    event('finish', "$result $reason");
    if (open(my $f, '>', '/out/status.txt')) { print $f "$result $reason\n"; close($f); }
    Irssi::command("quit m11 $reason");
}

sub offer {
    my ($why) = @_;
    $S{offers}++;
    my $flag = $E{MODE} eq 'passive' ? '-passive ' : '';
    my $cmd = "dcc send $flag$E{TARGET} $E{FILE}";
    event('offer', "$why /$cmd");
    $server->command($cmd);
}

sub in_channel {
    my ($nick) = @_;
    return 0 unless $server;
    my $ch = $server->channel_find($E{CHANNEL});
    return 0 unless $ch;
    return $ch->nick_find($nick) ? 1 : 0;
}

sub tick {
    return if $S{done};
    # Perl server objects are snapshots taken when wrapped: fetch a fresh one.
    $server = Irssi::server_find_tag($S{tag}) if $S{tag};
    my $age = time() - $S{t0};
    if (!$S{connected}) {
        finish('error', 'no IRC connection within 60 s') if $age > 60;
    } elsif (!$S{joined}) {
        if (in_channel($E{NICK})) { $S{joined} = 1; event('joined', $E{CHANNEL}); }
        elsif ($age > 90) { finish('error', "could not join $E{CHANNEL}"); }
        elsif ($server && $server->{connected} && time() - $S{join_at} > 10) {
            # irssi marks the server connected only after its own 001 handling.
            $S{join_at} = time();
            $server->command("join $E{CHANNEL}");
        }
    } elsif ($S{offers} == 0 && in_channel($E{TARGET})) {
        event('target_present', $E{TARGET});
        offer('target present');
    }
}

sub dcc_detail {
    my ($d) = @_;
    my @k = qw(type orig_type nick arg addr port size transfd skipped);
    return join(' ', map { "$_=" . ($d->{$_} // '') } grep { exists $d->{$_} } @k);
}

Irssi::signal_add('event 001', sub {
    my ($srv) = @_;
    $server = $srv;
    $S{tag} = $srv->{tag};
    $S{connected} = 1;
    event('connected', "$E{IRC_HOST}/$E{IRC_PORT}");
});
Irssi::signal_add('server disconnected', sub {
    finish('error', 'IRC connection lost') unless $S{done};
});
Irssi::signal_add('server connect failed', sub { finish('error', 'IRC connect failed'); });
Irssi::signal_add('message private', sub {
    my ($srv, $msg, $nick) = @_;
    return unless lc($nick) eq lc($E{TARGET});
    $msg =~ s/\s+$//;
    if ($msg eq 'resend') { offer('resend requested'); }
    elsif ($msg eq 'quit') { finish('ok', 'quit requested'); }
});
for my $sig ('dcc created', 'dcc connected', 'dcc closed', 'dcc rejected', 'dcc destroyed') {
    Irssi::signal_add($sig, sub { event($sig, dcc_detail($_[0])); });
}
Irssi::signal_add('dcc request send', sub { event('dcc request send', dcc_detail($_[0])); });
for my $sig ('dcc error connect', 'dcc error file open', 'dcc error send exists',
             'dcc error unknown type', 'dcc error close not found') {
    Irssi::signal_add($sig, sub { event($sig, join(' ', map { ref($_) ? dcc_detail($_) : ($_ // '') } @_)); });
}

my ($p1, $p2) = split /-/, $E{DCC_PORTS};
Irssi::settings_set_str('dcc_own_ip', $E{DCC_IP});
Irssi::settings_set_str('dcc_port', "$p1 $p2");
Irssi::settings_set_str('nick', $E{NICK});
Irssi::settings_set_str('user_name', $E{NICK});
Irssi::settings_set_str('real_name', 'M11 sender');
Irssi::settings_set_bool('settings_autosave', 0);
event('start', join(' ', map { "$_=$E{$_}" } sort keys %E));
event('settings', join(' ', (map { "$_=" . Irssi::settings_get_str($_) } qw(dcc_own_ip dcc_port)),
    (map { "$_=" . (Irssi::settings_get_bool($_) ? 'on' : 'off') }
        qw(dcc_mirc_ctcp dcc_send_replace_space_with_underscore)),
    'dcc_timeout=' . Irssi::settings_get_time('dcc_timeout') . 'ms'));
Irssi::timeout_add(1000, \&tick, undef);
Irssi::timeout_add_once($E{TIMEOUT_S} * 1000, sub { finish('ok', 'timeout'); }, undef);
Irssi::command("connect -nocap -rawlog /out/irssi-rawlog.txt $E{IRC_HOST} $E{IRC_PORT} \"\" $E{NICK}");
